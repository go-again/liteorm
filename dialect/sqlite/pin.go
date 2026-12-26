package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	liteorm "liteorm.org"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

var (
	errPinReleased = fmt.Errorf("sqlite: the pinned connection was released: %w", sql.ErrConnDone)
	errPinOpenTx   = errors.New("sqlite: the pinned connection was released without ending a transaction begun on it, which was rolled back")
)

// pin binds a DB carrying parent's options to sc, and returns it with the
// function that releases sc. release first ends the rows and transactions still
// open on the bound DB, because sql.Conn.Close waits for them.
func pin(ctx context.Context, sc *sql.Conn, parent *liteorm.DB) (bound *liteorm.DB, release func() error) {
	c := &pinnedConn{Conn: sqladapter.NewConn(sc, parent.Querier().(*conn).cfg), scope: pinned.NewScope()}
	release = func() error {
		var left error
		if c.scope.End(ctx) != nil {
			left = errPinOpenTx
		}
		return errors.Join(left, sc.Close())
	}
	return liteorm.New(c, sqlgen.SQLite, inheritOptions(parent)...), release
}

// pinnedConn is a connection from Pin or PinConn. Its scope tracks the rows and
// transactions open on it, for release to end.
type pinnedConn struct {
	*sqladapter.Conn
	scope *pinned.Scope
}

func (c *pinnedConn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if c.scope.Check() != nil {
		return nil, errPinReleased
	}
	rows, err := c.Conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	if rows, err = c.scope.Rows(rows); err != nil {
		return nil, errPinReleased
	}
	return rows, nil
}

func (c *pinnedConn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if c.scope.Check() != nil {
		return nil, errPinReleased
	}
	return c.Conn.ExecContext(ctx, query, args...)
}

func (c *pinnedConn) Ping(ctx context.Context) error {
	if c.scope.Check() != nil {
		return errPinReleased
	}
	return c.Conn.Ping(ctx)
}

func (c *pinnedConn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return c.BeginTx(ctx, liteorm.TxOptions{})
}

func (c *pinnedConn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if c.scope.Check() != nil {
		return nil, errPinReleased
	}
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if tx, err = c.scope.Tx(ctx, tx); err != nil {
		return nil, errPinReleased
	}
	return tx, nil
}

// RunOnConn runs fn on the pinned connection itself.
func (c *pinnedConn) RunOnConn(_ context.Context, fn func(q liteorm.Querier) error) error {
	return fn(c)
}

var (
	_ liteorm.Querier    = (*pinnedConn)(nil)
	_ liteorm.Beginner   = (*pinnedConn)(nil)
	_ liteorm.ConnPinner = (*pinnedConn)(nil)
	_ liteorm.Pinger     = (*pinnedConn)(nil)
)
