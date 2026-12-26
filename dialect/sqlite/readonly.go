package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
)

// beginReadOnly begins a read-only transaction on sc. It turns on PRAGMA
// query_only for the connection before BEGIN, so any write in the transaction
// fails with SQLITE_READONLY, and turns it back off when the transaction
// commits or rolls back, when ctx is done, or when it fails to begin. A
// connection that was already query-only is left that way. If release is set, sc
// is closed (returned to the pool) at the same point; otherwise it stays with
// its owner.
//
// A connection whose query_only setting cannot be restored is discarded
// rather than returned to the pool, so the pool never hands out a connection
// that refuses writes.
func beginReadOnly(ctx context.Context, sc *sql.Conn, cfg sqladapter.Config, opts liteorm.TxOptions, release bool) (liteorm.Tx, error) {
	// database/sql rolls a transaction back from a goroutine of its own when
	// the context it began with is done, which could still be running when
	// query_only is restored. The transaction therefore gets a context that only
	// this package cancels, and readOnlyTx rolls back when ctx is done.
	txCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t := &readOnlyTx{sc: sc, release: release, ctx: ctx, cancel: cancel}
	var on int
	if err := sc.QueryRowContext(ctx, "PRAGMA query_only").Scan(&on); err != nil {
		return nil, errors.Join(normalizeError(err), t.restoreConn())
	}
	t.restore = on == 0
	if t.restore {
		if _, err := sc.ExecContext(ctx, "PRAGMA query_only = 1"); err != nil {
			return nil, errors.Join(normalizeError(err), t.restoreConn())
		}
	}
	stop := context.AfterFunc(ctx, cancel) // ctx still interrupts the begin itself
	tx, err := sqladapter.BeginTx(txCtx, sc, cfg, opts)
	if began := stop(); err == nil && !began {
		_ = tx.Rollback(txCtx)
		err = ctx.Err()
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, context.Canceled) {
			err = ctxErr // the deadline, where txCtx only reports the cancellation
		}
		return nil, errors.Join(err, t.restoreConn())
	}
	t.Tx = tx
	t.mu.Lock() // the rollback below may start before t.stop is set
	defer t.mu.Unlock()
	t.stop = context.AfterFunc(ctx, func() { _ = t.Rollback(ctx) })
	return t, nil
}

// readOnlyTx is a read-only transaction on one connection, which it makes
// writable again when the transaction ends: when it commits, rolls back, or the
// context it began with is done. Savepoints nested in it come from the wrapped
// transaction and leave the connection query-only.
type readOnlyTx struct {
	liteorm.Tx
	sc      *sql.Conn
	release bool               // close sc when the transaction ends
	restore bool               // turn query_only back off when the transaction ends
	ctx     context.Context    // the context the caller began the transaction with
	cancel  context.CancelFunc // releases the transaction's own context

	mu    sync.Mutex // held while the transaction ends
	stop  func() bool
	ended bool
}

// Inner returns the transaction t adds the setting to (see SQLTx).
func (t *readOnlyTx) Inner() liteorm.Tx { return t.Tx }

func (t *readOnlyTx) Commit(ctx context.Context) error {
	return t.end(func() error {
		if err := t.ctx.Err(); err != nil {
			_ = t.Tx.Rollback(ctx)
			return err
		}
		return t.Tx.Commit(ctx)
	})
}

func (t *readOnlyTx) Rollback(ctx context.Context) error {
	return t.end(func() error { return t.Tx.Rollback(ctx) })
}

// end runs finish, which ends the transaction, then restores the connection.
// The connection is restored by the time any call to Commit or Rollback
// returns.
func (t *readOnlyTx) end(finish func() error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return sql.ErrTxDone
	}
	t.ended = true
	t.stop()
	return errors.Join(finish(), t.restoreConn())
}

// restoreConn restores the connection's query_only setting and releases it. It
// runs even when the transaction's context is done. If the setting cannot be
// restored the connection is closed and dropped from the pool, which is not an
// error for the caller.
func (t *readOnlyTx) restoreConn() error {
	t.cancel()
	if t.restore {
		if _, err := t.sc.ExecContext(context.WithoutCancel(t.ctx), "PRAGMA query_only = 0"); err != nil {
			// Returning driver.ErrBadConn from Raw makes database/sql close the
			// connection instead of reusing it.
			_ = t.sc.Raw(func(any) error { return driver.ErrBadConn })
		}
	}
	if t.release {
		if err := t.sc.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
			return err
		}
	}
	return nil
}
