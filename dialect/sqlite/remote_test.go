package sqlite_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
)

// openRemoteFake returns a remote session over the remotefake driver, whose
// connections, like quicSQL's, ignore the read-only hint of a transaction.
func openRemoteFake(t *testing.T) *liteorm.DB {
	t.Helper()
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.WrapDB(sdb)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(context.Background(), "CREATE TABLE ro (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestRemote_ReadOnlyTxRefused: a remote session cannot make a transaction
// refuse writes, so a ReadOnly transaction is an error from BeginTx — on the
// handle, on a pinned connection, and on a connection bound with WrapConn —
// rather than a transaction that would accept writes. Other transactions
// still begin and write.
func TestRemote_ReadOnlyTxRefused(t *testing.T) {
	ctx := context.Background()
	db := openRemoteFake(t)
	refused := func(where string, b *liteorm.DB) {
		t.Helper()
		tx, err := b.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
		if err == nil {
			_, werr := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)")
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: a read-only transaction began on a remote session (write err = %v), want an error", where, werr)
		}
		if !strings.Contains(err.Error(), "remote") {
			t.Errorf("%s: err = %v, want it to name the remote session", where, err)
		}
	}
	refused("handle", db)
	if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
		refused("pinned", p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, ok := sqlite.SQLDB(db)
	if !ok {
		t.Fatal("SQLDB: no *sql.DB for the remote session")
	}
	sc, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sc.Close() }()
	refused("WrapConn", sqlite.WrapConn(sc))

	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)")
		return err
	}); err != nil {
		t.Fatalf("read-write transaction: %v", err)
	}
}

// The test remote schemes. "liteormtest-down" stands for a server that cannot
// be reached, by a driver that, like quicSQL's, opens a connection without a
// round trip and has nothing to ping, so the first statement is what fails;
// "liteormtest-up" connects every connection to one local file.
// The schemes register once per process; upPath is set by every
// registerTestSchemes call, so each test connects to a file in its own
// temporary directory.
var (
	registerSchemes sync.Once
	upPath          atomic.Pointer[string]
	errUnreachable  = errors.New("dial liteormtest-down: connection refused")
)

func registerTestSchemes(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "up.db")
	upPath.Store(&path)
	registerSchemes.Do(func() {
		gosqlite.RegisterRemoteScheme("liteormtest-down", func(string) (driver.Conn, error) {
			return downConn{}, nil
		})
		gosqlite.RegisterRemoteScheme("liteormtest-up", func(string) (driver.Conn, error) {
			c, err := gosqlite.NewConnector(gosqlite.BuildDSN(gosqlite.Config{Path: *upPath.Load()}))
			if err != nil {
				return nil, err
			}
			return c.Connect(context.Background())
		})
	})
}

// TestOpen_RemoteConnects: Open with a remote DSN connects before it returns,
// as every other backend's Open does, so an unreachable server is an error
// from Open, not from the first query. A reachable one opens.
func TestOpen_RemoteConnects(t *testing.T) {
	registerTestSchemes(t)
	db, err := sqlite.Open(t.Context(), "liteormtest-down://nowhere.invalid:7777/app")
	if err == nil {
		_ = db.Close()
		t.Fatal("Open of an unreachable remote DSN succeeded, want an error")
	}
	if !errors.Is(err, errUnreachable) {
		t.Errorf("err = %v, want the connection error", err)
	}

	db, err = sqlite.Open(t.Context(), "liteormtest-up://localhost:7777/app")
	if err != nil {
		t.Fatalf("Open of a reachable remote DSN: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, ok := sqlite.Native(db); ok {
		t.Error("a remote DSN opened a local session")
	}
	if _, err := db.ExecContext(context.Background(), "CREATE TABLE IF NOT EXISTS up (id INTEGER PRIMARY KEY)"); err != nil {
		t.Errorf("query on the remote session: %v", err)
	}
}

// downConn is a lazily connecting remote connection whose server is down:
// opening it succeeds and every statement fails to reach the server.
type downConn struct{}

func (downConn) Prepare(string) (driver.Stmt, error) { return nil, errUnreachable }
func (downConn) Close() error                        { return nil }
func (downConn) Begin() (driver.Tx, error)           { return nil, errUnreachable }
func (downConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errUnreachable
}
func (downConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return nil, errUnreachable
}
