// Package remote is the plumbing the SQLite subpackages share to reach a
// remote (quicSQL) session's driver: telling a remote session from a local
// one, and running a driver capability on one of its connections.
package remote

import (
	"context"
	"database/sql"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

// DB returns the *sql.DB of a remote session opened by dialect/sqlite (WrapDB,
// or Open with a remote DSN). It returns false for a local session, a session
// of another backend, a transaction and a pinned connection.
func DB(sess liteorm.Session) (*sql.DB, bool) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false
	}
	qp, ok := sess.(interface{ Querier() liteorm.Querier })
	if !ok {
		return nil, false
	}
	return sqladapter.RawDB(qp.Querier())
}

// WithConn runs fn against the driver conn of a fresh pooled connection from
// db, type-asserting it to the capability interface C. It returns notSupported
// if the driver conn does not implement C.
func WithConn[C any](ctx context.Context, db *sql.DB, notSupported error, fn func(C) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return conn.Raw(func(dc any) error {
		c, ok := dc.(C)
		if !ok {
			return notSupported
		}
		return fn(c)
	})
}
