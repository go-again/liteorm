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

// Server reports whether src, a *sql.DB or a *sql.Conn, reaches a quicSQL server, by what
// its driver's connections can do: a pool of another driver wrapped as a remote session has
// the database in this process. The error is that of getting a connection.
func Server(ctx context.Context, src any) (bool, error) {
	var sc *sql.Conn
	switch s := src.(type) {
	case *sql.Conn:
		sc = s
	case *sql.DB:
		c, err := s.Conn(ctx)
		if err != nil {
			return false, err
		}
		defer func() { _ = c.Close() }()
		sc = c
	default:
		return false, nil
	}
	server := false
	err := sc.Raw(func(dc any) error {
		_, server = dc.(interface {
			StartCapture(ctx context.Context, tables []string) error
		})
		return nil
	})
	return server, err
}
