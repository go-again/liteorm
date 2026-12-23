package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// stubConnector opens connections that run nothing: enough for database/sql to
// pool them.
type stubConnector struct{}

func (stubConnector) Connect(context.Context) (driver.Conn, error) { return stubConn{}, nil }
func (stubConnector) Driver() driver.Driver                        { return nil }

type stubConn struct{}

func (stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("stub: no statements") }
func (stubConn) Close() error                        { return nil }
func (stubConn) Begin() (driver.Tx, error)           { return nil, errors.New("stub: no transactions") }

// TestPool_SizePool: the sizing reaches the *sql.DB — the open-connection cap
// shows in the pool statistics, the idle cap closes surplus released
// connections, and the lifetime closes an expired one — and zero values leave
// the database/sql defaults.
func TestPool_SizePool(t *testing.T) {
	ctx := context.Background()
	db := sql.OpenDB(stubConnector{})
	defer func() { _ = db.Close() }()
	p := NewPool(db, Config{Dialect: sqlgen.MySQL})

	p.SizePool(liteorm.PoolLimits{})
	if got := p.Stats().MaxOpenConnections; got != 0 {
		t.Fatalf("zero values: MaxOpenConnections = %d, want the default 0 (unlimited)", got)
	}

	p.SizePool(liteorm.PoolLimits{MaxOpen: 7, MaxIdle: 1})
	if got := p.Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("MaxOpenConnections = %d, want 7", got)
	}
	var held []*sql.Conn
	for range 3 {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	for _, c := range held {
		_ = c.Close()
	}
	if got := p.Stats().MaxIdleClosed; got != 2 {
		t.Fatalf("MaxIdleClosed = %d after releasing 3 connections with an idle cap of 1, want 2", got)
	}

	p.SizePool(liteorm.PoolLimits{MaxLifetime: time.Millisecond})
	if got := p.Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("a zero maxOpen changed MaxOpenConnections to %d, want 7 kept", got)
	}
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	_ = c.Close()
	if got := p.Stats().MaxLifetimeClosed; got < 1 {
		t.Fatalf("MaxLifetimeClosed = %d after a connection outlived its lifetime, want at least 1", got)
	}
}

// TestPool_SizePoolIdleTime: an idle connection is closed once it has been idle
// for MaxIdleTime.
func TestPool_SizePoolIdleTime(t *testing.T) {
	db := sql.OpenDB(stubConnector{})
	defer func() { _ = db.Close() }()
	p := NewPool(db, Config{Dialect: sqlgen.MySQL})
	p.SizePool(liteorm.PoolLimits{MaxIdleTime: time.Millisecond})
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	// database/sql looks for idle connections to close at most once a second.
	for deadline := time.Now().Add(5 * time.Second); p.Stats().MaxIdleTimeClosed == 0; {
		if time.Now().After(deadline) {
			t.Fatal("a connection idle past MaxIdleTime was not closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
