package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

// beginReadOnly begins a read-only transaction on sc. It turns on PRAGMA
// query_only for the connection before BEGIN, so any write in the transaction
// fails with SQLITE_READONLY, and turns it back off when the transaction
// commits or rolls back, or when it fails to begin. A connection that was
// already query-only is left that way. If release is set, sc is closed (returned
// to the pool) when the transaction ends; otherwise it stays with its owner.
//
// A connection whose query_only setting cannot be restored is discarded
// rather than returned to the pool, so the pool never hands out a connection
// that refuses writes.
func beginReadOnly(ctx context.Context, sc *sql.Conn, opts liteorm.TxOptions, release bool) (liteorm.Tx, error) {
	ro := &readOnlyTx{sc: sc, release: release}
	var on int
	if err := sc.QueryRowContext(ctx, "PRAGMA query_only").Scan(&on); err != nil {
		return nil, errors.Join(normalizeError(err), ro.end(ctx))
	}
	ro.restore = on == 0
	if ro.restore {
		if _, err := sc.ExecContext(ctx, "PRAGMA query_only = 1"); err != nil {
			return nil, errors.Join(normalizeError(err), ro.end(ctx))
		}
	}
	tx, err := sqladapter.BeginTx(ctx, sc, sqlgen.SQLite, normalizeError, opts)
	if err != nil {
		return nil, errors.Join(err, ro.end(ctx))
	}
	ro.Tx = tx
	return ro, nil
}

// readOnlyTx is a read-only transaction on one connection, which it makes
// writable again when the transaction ends. Savepoints nested in it come from
// the wrapped transaction and leave the connection query-only.
type readOnlyTx struct {
	liteorm.Tx
	sc      *sql.Conn
	release bool // close sc when the transaction ends
	restore bool // turn query_only back off when the transaction ends
}

func (t *readOnlyTx) Commit(ctx context.Context) error {
	return errors.Join(t.Tx.Commit(ctx), t.end(ctx))
}

func (t *readOnlyTx) Rollback(ctx context.Context) error {
	return errors.Join(t.Tx.Rollback(ctx), t.end(ctx))
}

// end restores the connection's query_only setting and releases it. It runs
// even when ctx is done, so a cancelled transaction still restores its
// connection. If the setting cannot be restored the connection is closed and
// dropped from the pool, which is not an error for the caller.
func (t *readOnlyTx) end(ctx context.Context) error {
	if t.sc == nil {
		return nil // already ended
	}
	sc := t.sc
	t.sc = nil
	if t.restore {
		if _, err := sc.ExecContext(context.WithoutCancel(ctx), "PRAGMA query_only = 0"); err != nil {
			// Returning driver.ErrBadConn from Raw makes database/sql close the
			// connection instead of reusing it.
			_ = sc.Raw(func(any) error { return driver.ErrBadConn })
		}
	}
	if t.release {
		if err := sc.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
			return err
		}
	}
	return nil
}
