package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/unsupported"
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
// that refuses writes. One whose setting doesn't hold, as it may be with the driver of a
// wrapped pool, begins no transaction.
func beginReadOnly(ctx context.Context, sc *sql.Conn, cfg sqladapter.Config, opts liteorm.TxOptions, release bool) (liteorm.BackendTx, error) {
	t := &readOnlyTx{sc: sc, release: release, ctx: ctx}
	on, err := queryOnly(ctx, sc)
	if t.restore = err == nil && !on; t.restore {
		if _, err = sc.ExecContext(ctx, "PRAGMA query_only = 1"); err == nil {
			on, err = queryOnly(ctx, sc)
		}
	}
	if err == nil && !on {
		err = errNotQueryOnly
	}
	if err != nil {
		return nil, errors.Join(cfg.Normalize(err), t.restoreConn())
	}
	tx, err := sqladapter.BeginTx(ctx, sc, cfg, opts)
	if err != nil {
		return nil, errors.Join(err, t.restoreConn())
	}
	t.BackendTx = tx
	t.mu.Lock() // the rollback below may start before t.stop is set
	defer t.mu.Unlock()
	t.stop = context.AfterFunc(ctx, func() { _ = t.Rollback(ctx) })
	return t, nil
}

var errNotQueryOnly = unsupported.Mark(errors.New("sqlite: no read-only transaction: PRAGMA query_only has no effect on this connection"))

// queryOnly reports whether sc refuses writes.
func queryOnly(ctx context.Context, sc *sql.Conn) (on bool, err error) {
	err = sc.QueryRowContext(ctx, "PRAGMA query_only").Scan(&on)
	return on, err
}

// readOnlyTx is a read-only transaction on one connection, which it makes
// writable again when the transaction ends: when it commits, rolls back, or the
// context it began with is done. Savepoints nested in it come from the wrapped
// transaction and leave the connection query-only.
type readOnlyTx struct {
	liteorm.BackendTx
	sc      *sql.Conn
	release bool            // close sc when the transaction ends
	restore bool            // turn query_only back off when the transaction ends
	ctx     context.Context // the context the caller began the transaction with

	mu    sync.Mutex // held while the transaction ends
	stop  func() bool
	ended bool
}

// Inner returns the transaction t adds the setting to (see SQLTx).
func (t *readOnlyTx) Inner() liteorm.BackendTx { return t.BackendTx }

func (t *readOnlyTx) Commit(ctx context.Context) error {
	return t.end(func() error { return t.BackendTx.Commit(ctx) })
}

func (t *readOnlyTx) Rollback(ctx context.Context) error {
	return t.end(func() error { return t.BackendTx.Rollback(ctx) })
}

// end runs finish, which ends the transaction, or says that it has ended, then restores
// the connection. The connection is restored by the time any call to Commit or Rollback
// returns.
func (t *readOnlyTx) end(finish func() error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return finish()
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
