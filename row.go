package liteorm

import (
	"context"
	"database/sql"
	"errors"
)

// Row is the result of QueryRowContext: at most one row, with every error (the
// query's own included) deferred to Scan. Call Scan once: until then the row
// holds its connection.
type Row struct {
	rows Rows
	err  error // the query's error; rows is nil when it is set
}

// newRow wraps the outcome of a query.
func newRow(rows Rows, err error) *Row { return &Row{rows: rows, err: err} }

// Scan copies the columns of the first row into dest and closes the result,
// discarding any further rows. It returns the query's error if it failed, and
// ErrNoRows if it returned no row. A *sql.RawBytes destination is an error,
// since the bytes it would refer to are gone once Scan returns.
func (r *Row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer func() { _ = r.rows.Close() }()
	for _, d := range dest {
		if _, ok := d.(*sql.RawBytes); ok {
			return errors.New("liteorm: a sql.RawBytes destination is not allowed on Row.Scan")
		}
	}
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	// A statement can still fail after its first row; a backend that learns of
	// it only when the result is closed reports it through Err.
	if err := r.rows.Close(); err != nil {
		return err
	}
	return r.rows.Err()
}

// Err returns the query's error, if it failed, without scanning; Scan returns
// the same error.
func (r *Row) Err() error { return r.err }

// QueryRowContext runs a query that returns at most one row, under the same
// observers and logging as QueryContext. It never returns nil: an error is
// deferred until Row.Scan, which returns ErrNoRows when there is no row.
//
//	var n int64
//	err := db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *Row {
	return newRow(db.query(ctx, db.q, query, args))
}

// QueryRowContext runs a query that returns at most one row inside the
// transaction (see DB.QueryRowContext).
func (t *BoundTx) QueryRowContext(ctx context.Context, query string, args ...any) *Row {
	return newRow(t.query(ctx, t.tx, query, args))
}
