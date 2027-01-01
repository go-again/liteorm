package sqlite_test

import (
	"context"
	"database/sql"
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
	db, _ := openRemoteFakeServer(t)
	return db
}

func openRemoteFakeServer(t *testing.T) (*liteorm.DB, *remotefake.Server) {
	t.Helper()
	sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.WrapDB(sdb)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(context.Background(), "CREATE TABLE ro (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return db, srv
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
			_, werr := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (1)")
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

	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (1)")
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
// from Open, not from the first query, and from Ping on a handle that didn't
// connect. A reachable one opens.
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

	sdb, err := sql.Open(gosqlite.DriverName, "liteormtest-down://nowhere.invalid:7777/app")
	if err != nil {
		t.Fatal(err)
	}
	down := sqlite.WrapDB(sdb)
	defer func() { _ = down.Close() }()
	if err := down.Ping(t.Context()); !errors.Is(err, errUnreachable) {
		t.Errorf("Ping = %v, want the connection error", err)
	}

	db, err = sqlite.Open(t.Context(), "liteormtest-up://localhost:7777/app")
	if err != nil {
		t.Fatalf("Open of a reachable remote DSN: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, ok := sqlite.Native(db); ok {
		t.Error("a remote DSN opened a local session")
	}
	if _, err := db.Exec(context.Background(), "CREATE TABLE IF NOT EXISTS up (id INTEGER PRIMARY KEY)"); err != nil {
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

// TestWrapConn_RunPinnedEndsWhatIsOpen: a WrapConn handle doesn't own its
// connection, so work left open on it keeps sql.Conn.Close waiting; RunPinned on
// the handle ends what its callback left open, reports a transaction, and leaves
// the connection open for its owner, who can use it and close it.
func TestWrapConn_RunPinnedEndsWhatIsOpen(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		open    func(p *liteorm.DB) error
		wantErr bool
	}{
		"rows": {open: func(p *liteorm.DB) error {
			rows, err := p.Query(ctx, "SELECT 1")
			if err == nil && !rows.Next() {
				err = errors.New("no row to hold open")
			}
			return err
		}},
		"transaction": {open: func(p *liteorm.DB) error {
			tx, err := p.Begin(ctx)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "INSERT INTO ro (n) VALUES (1)")
			return err
		}, wantErr: true},
		"transaction in a nested RunPinned": {open: func(p *liteorm.DB) error {
			return p.RunPinned(ctx, func(p *liteorm.DB) error {
				_, err := p.Begin(ctx)
				return err
			})
		}, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := sqlite.SQLDB(openRemoteFake(t))
			sc, err := raw.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			bound := sqlite.WrapConn(sc)
			var used *liteorm.DB
			err = bound.RunPinned(ctx, func(p *liteorm.DB) error {
				used = p
				return tc.open(p)
			})
			if (err != nil) != tc.wantErr {
				t.Errorf("RunPinned = %v, want an error: %v", err, tc.wantErr)
			}
			if _, err := used.Exec(ctx, "SELECT 1"); !errors.Is(err, sql.ErrConnDone) {
				t.Errorf("the callback's handle after RunPinned: %v, want sql.ErrConnDone", err)
			}
			if n := scalarN(t, bound, "SELECT count(*) FROM ro"); n != 0 {
				t.Errorf("%d rows, want the transaction rolled back", n)
			}
			_ = releaseWithin(t, sc.Close)
		})
	}
}
