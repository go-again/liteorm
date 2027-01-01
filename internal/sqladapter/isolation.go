package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	liteorm "liteorm.org"
)

// resetTimeout bounds the statement that resets a connection's isolation level.
const resetTimeout = 5 * time.Second

// beginIsolated begins a transaction on a backend with cfg.ResetIsolation. It holds the
// connection until the transaction has ended, and then resets the isolation level if o
// carries one.
func beginIsolated(ctx context.Context, src TxBeginner, cfg Config, o *sql.TxOptions) (liteorm.BackendTx, error) {
	switch s := src.(type) {
	case *sql.Conn:
		return beginIsolatedOn(ctx, s, cfg, o, false)
	case *sql.DB:
		// An idle connection the server has dropped reports driver.ErrBadConn
		// when the transaction begins and leaves the pool. Begin again on
		// another, as sql.DB.BeginTx does, past every idle one.
		for tries := s.Stats().Idle; ; tries-- {
			sc, err := s.Conn(ctx)
			if err != nil {
				return nil, cfg.normalize()(err)
			}
			tx, err := beginIsolatedOn(ctx, sc, cfg, o, true)
			if tries > 0 && errors.Is(err, driver.ErrBadConn) {
				continue
			}
			return tx, err
		}
	default:
		return nil, fmt.Errorf("liteorm: cannot set an isolation level on a transaction begun on %T", src)
	}
}

// beginIsolatedOn is beginIsolated on sc, which it closes when the transaction
// ends, or fails to begin, if release is set.
func beginIsolatedOn(ctx context.Context, sc *sql.Conn, cfg Config, o *sql.TxOptions, release bool) (liteorm.BackendTx, error) {
	return beginOwn(ctx, sc, &isolatedTx{sc: sc, cfg: cfg, release: release, level: o.Isolation != sql.LevelDefault}, o)
}

// beginOwn begins t on src with a context that only this package cancels. database/sql
// rolls a transaction back from a goroutine of its own when the context it began with is
// done. Its Rollback and Commit return before that has sent the ROLLBACK, and the next
// statement on a pinned connection could still run in the transaction and be lost with it.
// Some drivers also roll back under that context, which can leave the connection unusable.
// So t rolls back itself when ctx is done.
func beginOwn(ctx context.Context, src TxBeginner, t *isolatedTx, o *sql.TxOptions) (liteorm.BackendTx, error) {
	cfg := t.cfg
	if err := ctx.Err(); err != nil { // nothing is sent, and the connection is as it was
		if t.release {
			_ = t.sc.Close()
		}
		return nil, err
	}
	txCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel) // ctx still interrupts the begin itself
	tx, err := src.BeginTx(txCtx, o)
	began := stop()
	t.ctx, t.cancel = ctx, cancel
	// When ctx ended meanwhile the server may have begun the transaction all the same. The
	// driver of SQL Server then returns an error and leaves it open, and what runs on the
	// connection next would be lost with it. When the driver returns no error, database/sql
	// rolls back under txCtx, which is done, and that driver doesn't read the answer, so that
	// the next statement fails.
	t.broken = !began
	if err == nil && !began {
		_ = tx.Rollback()
		err = context.Canceled
	}
	if err != nil {
		cancel()
		t.reset()
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, context.Canceled) {
			return nil, ctxErr
		}
		return nil, cfg.normalize()(err)
	}
	a := newTxAdapter(tx, cfg)
	a.begun = ctx
	t.BackendTx = a
	t.mu.Lock() // the rollback below may start before t.stop is set
	defer t.mu.Unlock()
	t.stop = context.AfterFunc(ctx, func() {
		_ = t.end(func() error { t.cut = t.cutShort(); return nil })
	})
	return t, nil
}

// isolatedTx is a transaction that has a context of its own and rolls back when the one it
// began with is done. When it ends, it returns its connection to the default isolation
// level, if it has another.
type isolatedTx struct {
	liteorm.BackendTx
	sc      *sql.Conn // the connection, when it needs a reset or can break, or nil
	cfg     Config
	release bool               // close sc when the transaction ends
	level   bool               // it has an isolation level of its own
	broken  bool               // sc isn't fit for another statement
	ctx     context.Context    // the context the caller began the transaction with
	cancel  context.CancelFunc // releases the transaction's own context

	mu    sync.Mutex // held while the transaction ends
	stop  func() bool
	ended bool
	cut   error // for a later Commit, when the transaction was rolled back and ctx is done
}

// Inner returns the transaction t adds the reset to (see pinned.Unwrap).
func (t *isolatedTx) Inner() liteorm.BackendTx { return t.BackendTx }

func (t *isolatedTx) Commit(ctx context.Context) error {
	err := t.end(func() error {
		if t.ctx.Err() != nil {
			return t.cutShort()
		}
		return t.BackendTx.Commit(ctx)
	})
	if t.cut != nil && errors.Is(err, sql.ErrTxDone) { // it is set before end returns, once
		return fmt.Errorf("%w: %w", t.cut, err)
	}
	return err
}

// cutShort rolls back the transaction, whose context is done, and returns the error of a
// Commit: the context's, and that the database had ended the transaction already, if so.
func (t *isolatedTx) cutShort() error {
	err := t.ctx.Err()
	if lost := t.BackendTx.Rollback(t.ctx); errors.Is(lost, liteorm.ErrTransactionLost) {
		return fmt.Errorf("%w: %w", err, lost)
	}
	return err
}

func (t *isolatedTx) Rollback(ctx context.Context) error {
	return t.end(func() error { t.cut = t.ctx.Err(); return t.BackendTx.Rollback(ctx) })
}

// end runs finish, which ends the transaction, then resets the connection. The
// connection is reset by the time any call to Commit or Rollback returns.
func (t *isolatedTx) end(finish func() error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return sql.ErrTxDone
	}
	t.ended = true
	t.stop()
	err := finish()
	t.cancel()
	t.reset()
	return err
}

// reset returns the connection to the default isolation level, if the transaction had
// another, even when the transaction's context is done, and releases it. A connection
// that is broken or can't be reset is closed and dropped from the pool, which is not an
// error for the caller: the transaction's own outcome stands.
func (t *isolatedTx) reset() {
	if t.sc == nil {
		return
	}
	if !t.broken && t.level {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.ctx), resetTimeout)
		defer cancel()
		_, err := t.sc.ExecContext(ctx, t.cfg.ResetIsolation)
		t.broken = err != nil
	}
	if t.broken {
		// Returning driver.ErrBadConn from Raw makes database/sql close the
		// connection instead of reusing it.
		_ = t.sc.Raw(func(any) error { return driver.ErrBadConn })
	}
	if t.release {
		_ = t.sc.Close()
	}
}
