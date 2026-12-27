package sqlite_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// openWrappedPool returns a pool of one connection that LiteORM didn't open, with a table ro.
func openWrappedPool(t *testing.T) *sql.DB {
	t.Helper()
	pool, err := sql.Open(gosqlite.DriverName, filepath.Join(t.TempDir(), "wrapped.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(1)
	if _, err := pool.Exec("CREATE TABLE ro (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return pool
}

// TestReadOnlyTxOfWrappedPool: a read-only transaction on a wrapped pool whose database is in
// this process refuses writes, and its connection takes them again afterward.
func TestReadOnlyTxOfWrappedPool(t *testing.T) {
	ctx := t.Context()
	pool := openWrappedPool(t)
	check := func(where string, db *liteorm.DB) {
		t.Helper()
		const insert = "INSERT INTO ro (n) VALUES (1)"
		for range 2 {
			tx, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("%s: %v", where, err)
			}
			if _, err := tx.Exec(ctx, insert); !isReadOnlyErr(err) {
				t.Errorf("%s: a write gave %v, want ErrReadOnly", where, err)
			}
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM ro").Scan(&n); err != nil {
				t.Errorf("%s: a read: %v", where, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("%s: %v", where, err)
			}
			if _, err := db.Exec(ctx, insert); err != nil {
				t.Errorf("%s: a write after the transaction: %v", where, err)
			}
		}
	}
	db := sqlite.WrapDB(pool)
	check("pool", db)
	if err := db.RunPinned(ctx, func(p *liteorm.DB) error { check("pinned", p); return nil }); err != nil {
		t.Fatal(err)
	}
	sc, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sc.Close() }()
	check("WrapConn", sqlite.WrapConn(sc))
}

// deafConnector opens connections on which PRAGMA query_only = 1 does nothing.
type deafConnector struct {
	driver.Connector
}

type deafConn struct{ driver.Conn }

func (c deafConnector) Connect(ctx context.Context) (driver.Conn, error) {
	dc, err := c.Connector.Connect(ctx)
	return deafConn{dc}, err
}

func (c deafConn) Prepare(query string) (driver.Stmt, error) {
	if strings.HasPrefix(query, "PRAGMA query_only =") {
		query = "SELECT 1"
	}
	return c.Conn.Prepare(query)
}

// fileConnector opens the database path with d.
type fileConnector struct {
	d    driver.Driver
	path string
}

func (c fileConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open(c.path) }
func (c fileConnector) Driver() driver.Driver                        { return c.d }

// TestReadOnlyTxNeedsQueryOnly: where the setting that refuses writes doesn't hold, there is
// no read-only transaction.
func TestReadOnlyTxNeedsQueryOnly(t *testing.T) {
	ctx := t.Context()
	pool := sql.OpenDB(deafConnector{fileConnector{openWrappedPool(t).Driver(), filepath.Join(t.TempDir(), "deaf.db")}})
	defer func() { _ = pool.Close() }()
	db := sqlite.WrapDB(pool)
	if _, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true}); !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), "query_only") {
		t.Errorf("BeginTx gave %v, want ErrUnsupported about query_only", err)
	}
	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		_, err := tx.Exec(ctx, "CREATE TABLE t (n INTEGER)")
		return err
	}); err != nil {
		t.Errorf("a transaction that writes: %v", err)
	}
}
