package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

const resetStmt = "RESET ISOLATION"

// levelServer opens connections that keep the isolation level of their last
// transaction until resetStmt runs, as SQL Server sessions do.
type levelServer struct {
	mu       sync.Mutex
	opened   int
	closed   int
	beginErr error  // returned by the next BeginTx, after it has set the level
	resetErr error  // returned by resetStmt
	stale    int    // connections numbered up to this one are dead
	resets   int    // times resetStmt ran
	began    func() // called when a transaction has begun
	beganErr error  // returned by BeginTx when a transaction has begun
	commits  int
}

func (s *levelServer) Connect(context.Context) (driver.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened++
	return &levelConn{s: s, id: s.opened}, nil
}
func (*levelServer) Driver() driver.Driver { return nil }

type levelConn struct {
	s     *levelServer
	id    int
	level driver.IsolationLevel
	inTx  bool
}

func (*levelConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no statements") }
func (*levelConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (*levelConn) ResetSession(context.Context) error  { return nil }
func (*levelConn) IsValid() bool                       { return true }

func (c *levelConn) Close() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.closed++
	return nil
}

func (c *levelConn) BeginTx(_ context.Context, o driver.TxOptions) (driver.Tx, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.id <= c.s.stale {
		return nil, driver.ErrBadConn
	}
	if o.Isolation != 0 {
		c.level = o.Isolation
	}
	if err := c.s.beginErr; err != nil {
		c.s.beginErr = nil
		return nil, err
	}
	c.inTx = true
	if c.s.began != nil {
		c.s.began()
	}
	if c.s.beganErr != nil {
		return nil, c.s.beganErr
	}
	return c, nil
}
func (c *levelConn) Commit() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.commits++
	c.inTx = false
	return nil
}
func (c *levelConn) Rollback() error { c.inTx = false; return nil }

func (c *levelConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if query == resetStmt {
		c.s.resets++
		if c.s.resetErr != nil {
			return nil, c.s.resetErr
		}
		c.level = 0
	}
	return driver.RowsAffected(0), nil
}

func newLevelPool(t *testing.T, s *levelServer) *Pool {
	t.Helper()
	db := sql.OpenDB(s)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return NewPool(db, Config{Dialect: sqlgen.MSSQL, ResetIsolation: resetStmt})
}

// state returns the level of the pool's one connection, whether it is in a
// transaction, and its number. It fails when the connection isn't returned to
// the pool in time.
func state(t *testing.T, p *Pool) (level sql.IsolationLevel, inTx bool, id int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sc, err := p.db.Conn(ctx)
	if err != nil {
		t.Fatalf("the connection was not returned to the pool: %v", err)
	}
	defer func() { _ = sc.Close() }()
	if err := sc.Raw(func(dc any) error {
		c := dc.(*levelConn)
		level, inTx, id = sql.IsolationLevel(c.level), c.inTx, c.id
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return level, inTx, id
}

func wantReset(t *testing.T, p *Pool) {
	t.Helper()
	if level, inTx, _ := state(t, p); level != sql.LevelDefault || inTx {
		t.Errorf("connection back in the pool at level %v (in a transaction: %v), want the default level and none", level, inTx)
	}
}

var serializable = liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}

func TestResetIsolation_AfterTheTransactionEnds(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(liteorm.BackendTx) error{
		"commit":   func(tx liteorm.BackendTx) error { return tx.Commit(ctx) },
		"rollback": func(tx liteorm.BackendTx) error { return tx.Rollback(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			p := newLevelPool(t, &levelServer{})
			tx, err := p.BeginTx(ctx, serializable)
			if err != nil {
				t.Fatal(err)
			}
			if err := end(tx); err != nil {
				t.Fatal(err)
			}
			wantReset(t, p)
			if err := tx.Rollback(ctx); !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("a second end = %v, want sql.ErrTxDone", err)
			}
		})
	}
}

// TestResetIsolation_OnContextDone: ending the context a transaction began with
// rolls it back and gives its connection back, reset, without a Rollback call.
func TestResetIsolation_OnContextDone(t *testing.T) {
	p := newLevelPool(t, &levelServer{})
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := p.BeginTx(ctx, serializable)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	wantReset(t, p)
	if err := tx.Commit(context.Background()); !errors.Is(err, sql.ErrTxDone) && !errors.Is(err, context.Canceled) {
		t.Errorf("Commit after the context ended = %v, want an error saying so", err)
	}

	if _, err := p.BeginTx(ctx, serializable); !errors.Is(err, context.Canceled) {
		t.Errorf("BeginTx under a done context = %v, want context.Canceled", err)
	}
	wantReset(t, p)
}

// TestResetIsolation_CommitAfterContextDone: a Commit that comes before the
// rollback a done context starts does not commit: it rolls back and returns the
// context's error.
func TestResetIsolation_CommitAfterContextDone(t *testing.T) {
	s := &levelServer{}
	p := newLevelPool(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := p.BeginTx(ctx, serializable)
	if err != nil {
		t.Fatal(err)
	}
	tx.(*isolatedTx).stop() // Commit is first
	cancel()
	if err := tx.Commit(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Commit = %v, want context.Canceled", err)
	}
	if s.commits != 0 {
		t.Error("the transaction committed")
	}
	wantReset(t, p)
}

// TestResetIsolation_SecondEndLeavesTheConnectionAlone: ending a transaction
// again returns sql.ErrTxDone and does not touch its connection, which may be in
// a later transaction by then.
func TestResetIsolation_SecondEndLeavesTheConnectionAlone(t *testing.T) {
	ctx := context.Background()
	s := &levelServer{}
	p := newLevelPool(t, s)
	if err := p.RunOnConn(ctx, func(q liteorm.Querier) error {
		first, err := q.(liteorm.Beginner).BeginTx(ctx, serializable)
		if err != nil {
			return err
		}
		if err := first.Commit(ctx); err != nil {
			return err
		}
		second, err := q.(liteorm.Beginner).BeginTx(ctx, serializable)
		if err != nil {
			return err
		}
		for name, end := range map[string]func(context.Context) error{"Commit": first.Commit, "Rollback": first.Rollback} {
			if err := end(ctx); !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("%s after Commit = %v, want sql.ErrTxDone", name, err)
			}
		}
		if s.resets != 1 {
			t.Errorf("the connection was reset %d times during the second transaction, want 0", s.resets-1)
		}
		return second.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	wantReset(t, p)
}

func TestResetIsolation_AfterAFailedBegin(t *testing.T) {
	refused := errors.New("begin refused")
	p := newLevelPool(t, &levelServer{beginErr: refused})
	if _, err := p.BeginTx(context.Background(), serializable); !errors.Is(err, refused) {
		t.Fatalf("BeginTx = %v, want the driver's error", err)
	}
	wantReset(t, p)
}

// TestContextDoneAsTheTransactionBegins: a transaction whose context ends when the server
// has begun it is over, and its connection, on which the rollback may have failed or which
// may still have the transaction, leaves the pool.
func TestContextDoneAsTheTransactionBegins(t *testing.T) {
	for i, opts := range []liteorm.TxOptions{{}, serializable, {}, serializable} {
		s := &levelServer{}
		if i >= 2 {
			s.beganErr = context.Canceled
		}
		p := newLevelPool(t, s)
		ctx, cancel := context.WithCancel(context.Background())
		s.began = cancel
		if _, err := p.BeginTx(ctx, opts); !errors.Is(err, context.Canceled) {
			t.Errorf("BeginTx with level %v: %v, want the error of the context", opts.IsoLevel, err)
		}
		if level, inTx, id := state(t, p); level != sql.LevelDefault || inTx || id != 2 {
			t.Errorf("the pool has connection %d at level %v (in a transaction: %v), want a new one", id, level, inTx)
		}
	}
}

// TestContextDoneBeforeTheTransaction: a transaction whose context is done already sends
// nothing, and its connection stays as it was, a pinned one too.
func TestContextDoneBeforeTheTransaction(t *testing.T) {
	ctx := context.Background()
	done, cancel := context.WithCancel(ctx)
	cancel()
	s := &levelServer{began: func() { t.Error("a transaction began") }}
	p := newLevelPool(t, s)
	if err := p.RunOnConn(ctx, func(q liteorm.Querier) error {
		if _, err := q.(liteorm.Beginner).BeginTx(done, serializable); !errors.Is(err, context.Canceled) {
			t.Errorf("BeginTx = %v, want the error of the context", err)
		}
		_, err := q.Exec(ctx, "SELECT 1")
		return err
	}); err != nil {
		t.Error(err)
	}
	if _, _, id := state(t, p); id != 1 {
		t.Errorf("the pool has connection %d, want the first", id)
	}
}

// TestResetIsolation_FailedResetDropsTheConnection: the transaction's outcome
// stands, and a connection left at its level is never reused.
func TestResetIsolation_FailedResetDropsTheConnection(t *testing.T) {
	ctx := context.Background()
	s := &levelServer{resetErr: errors.New("reset refused")}
	p := newLevelPool(t, s)
	tx, err := p.BeginTx(ctx, serializable)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("Commit = %v, want nil: the transaction committed", err)
	}
	if _, _, id := state(t, p); id != 2 || s.closed != 1 {
		t.Errorf("connection %d in the pool, %d closed; want a new connection and the first one closed", id, s.closed)
	}
}

// TestResetIsolation_OnAPinnedConnection: a pinned connection is reset and stays
// pinned.
func TestResetIsolation_OnAPinnedConnection(t *testing.T) {
	ctx := context.Background()
	p := newLevelPool(t, &levelServer{})
	if err := p.RunOnConn(ctx, func(q liteorm.Querier) error {
		for range 2 {
			tx, err := q.(liteorm.Beginner).BeginTx(ctx, serializable)
			if err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
		}
		_, err := q.Exec(ctx, "still pinned")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantReset(t, p)
}

// TestBeginIsolated_SkipsStaleConnections: idle connections the server dropped
// are passed over, however many there are.
func TestBeginIsolated_SkipsStaleConnections(t *testing.T) {
	ctx := context.Background()
	const idle = 5
	s := &levelServer{}
	db := sql.OpenDB(s)
	defer func() { _ = db.Close() }()
	db.SetMaxIdleConns(idle)
	var held []*sql.Conn
	for range idle {
		sc, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, sc)
	}
	for _, sc := range held {
		_ = sc.Close()
	}
	s.stale = idle
	tx, err := NewPool(db, Config{Dialect: sqlgen.MSSQL, ResetIsolation: resetStmt}).BeginTx(ctx, serializable)
	if err != nil {
		t.Fatalf("BeginTx past %d stale connections: %v", idle, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestDefaultLevelIsNotReset: a transaction at the default level costs no extra
// statement and holds no connection of its own.
func TestDefaultLevelIsNotReset(t *testing.T) {
	ctx := context.Background()
	p := newLevelPool(t, &levelServer{resetErr: errors.New("must not run")})
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tx.(*txAdapter); !ok {
		t.Errorf("a default transaction is a %T, want a plain one", tx)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, id := state(t, p); id != 1 {
		t.Errorf("connection %d in the pool, want the first one kept", id)
	}
}
