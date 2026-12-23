package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
)

// singleConnBackends opens every available backend with a pool of one
// connection and the given options, so each statement runs on the connection
// the last one used and a connection that is not given back shows as a timeout.
func singleConnBackends(t *testing.T, opts ...liteorm.Option) []liveDB {
	t.Helper()
	opts = append(opts, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1}))
	var out []liveDB
	for _, b := range []struct {
		id   conformance.BackendID
		dsn  string
		open func(context.Context, string, ...liteorm.Option) (*liteorm.DB, error)
	}{
		{conformance.BackendSQLite, filepath.Join(t.TempDir(), "single.db"), sqlite.Open},
		{conformance.BackendPostgres, os.Getenv("LITEORM_PG_DSN"), postgres.Open},
		{conformance.BackendMySQL, os.Getenv("LITEORM_MYSQL_DSN"), mysql.Open},
		{conformance.BackendMariaDB, os.Getenv("LITEORM_MARIADB_DSN"), mysql.Open},
		{conformance.BackendMSSQL, os.Getenv("LITEORM_MSSQL_DSN"), mssql.Open},
	} {
		if b.dsn == "" {
			continue
		}
		db, err := b.open(t.Context(), b.dsn, opts...)
		if err != nil {
			t.Fatalf("open %s: %v", b.id, err)
		}
		// In the background: on Postgres a connection a failed test still holds
		// would block Close, and with it the test binary.
		t.Cleanup(func() { go func() { _ = db.Close() }() })
		out = append(out, liveDB{id: b.id, db: db})
	}
	return out
}

// sessionIsolation reads the isolation level a transaction begun at the default
// level runs at on db's connection.
func sessionIsolation(t *testing.T, id conformance.BackendID, db *liteorm.DB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const innodbLevel = "SELECT trx_isolation_level FROM information_schema.innodb_trx WHERE trx_mysql_thread_id = CONNECTION_ID()"
	innodb := id == conformance.BackendMySQL || id == conformance.BackendMariaDB
	query := map[conformance.BackendID]string{
		conformance.BackendSQLite:   "SELECT 'read_uncommitted=' || read_uncommitted FROM pragma_read_uncommitted",
		conformance.BackendPostgres: "SELECT current_setting('transaction_isolation')",
		conformance.BackendMySQL:    innodbLevel,
		conformance.BackendMariaDB:  innodbLevel,
		conformance.BackendMSSQL:    "SELECT CAST(transaction_isolation_level AS VARCHAR(10)) FROM sys.dm_exec_sessions WHERE session_id = @@SPID",
	}[id]
	if innodb {
		// InnoDB lists a transaction once it has read a table.
		if err := scanOne(ctx, tx, "SELECT COUNT(*) FROM isolation_rows", new(int)); err != nil {
			t.Fatal(err)
		}
	}
	var level string
	err = scanOne(ctx, tx, query, &level)
	for range 10 {
		if !innodb || !errors.Is(err, liteorm.ErrNoRows) {
			break
		}
		// innodb_trx is a cached view, refreshed when unread for 100ms.
		time.Sleep(150 * time.Millisecond)
		err = scanOne(ctx, tx, query, &level)
	}
	if err != nil {
		t.Fatal(err)
	}
	return level
}

func scanOne(ctx context.Context, sess liteorm.Querier, query string, dest any) error {
	rows, err := sess.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return liteorm.ErrNoRows
	}
	return rows.Scan(dest)
}

// TestIsolationLevelEndsWithTheTransaction: a pooled connection runs at the
// backend's default isolation level after a transaction at any other level
// commits, rolls back or is ended by its context.
func TestIsolationLevelEndsWithTheTransaction(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS isolation_rows", "CREATE TABLE isolation_rows (id INT PRIMARY KEY)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS isolation_rows") })
			want := sessionIsolation(t, b.id, b.db)
			if b.id == conformance.BackendMSSQL && want != "2" {
				t.Fatalf("a new session's transaction_isolation_level = %s, want 2 (read committed)", want)
			}
			for i, lvl := range []liteorm.IsoLevel{liteorm.IsoReadUncommitted, liteorm.IsoReadCommitted, liteorm.IsoRepeatableRead, liteorm.IsoSerializable} {
				for j, end := range []string{"commit", "rollback", "context"} {
					txCtx, cancel := context.WithCancel(ctx)
					tx, err := b.db.BeginTx(txCtx, liteorm.TxOptions{IsoLevel: lvl})
					if err != nil {
						t.Fatalf("BeginTx(%q): %v", lvl, err)
					}
					if _, err := tx.ExecContext(ctx, "INSERT INTO isolation_rows (id) VALUES ("+string(rune('1'+i))+string(rune('0'+j))+")"); err != nil {
						t.Fatalf("%q: %v", lvl, err)
					}
					switch end {
					case "commit":
						err = tx.Commit(ctx)
					case "rollback":
						err = tx.Rollback(ctx)
					case "context":
						cancel()
						_ = tx.Rollback(ctx) // Postgres needs it to give the connection back
					}
					cancel()
					if err != nil {
						t.Errorf("%q: %s: %v", lvl, end, err)
					}
					if got := sessionIsolation(t, b.id, b.db); got != want {
						t.Errorf("after a %q transaction ended by %s the connection runs at %s, want the default %s", lvl, end, got, want)
					}
				}
			}
			if n := queryInt(t, b.db, "SELECT COUNT(*) FROM isolation_rows"); n != 4 {
				t.Errorf("%d rows, want the 4 committed ones", n)
			}
		})
	}
}

// TestCommitAfterContextDone: on the database/sql backends with isolation
// levels, a transaction whose context has ended does not commit, however soon
// Commit follows, and its connection goes back to the pool at the default level.
func TestCommitAfterContextDone(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		if b.id == conformance.BackendSQLite || b.id == conformance.BackendPostgres {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS isolation_rows", "CREATE TABLE isolation_rows (id INT PRIMARY KEY)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS isolation_rows") })
			want := sessionIsolation(t, b.id, b.db)
			for range 20 {
				txCtx, cancel := context.WithCancel(ctx)
				tx, err := b.db.BeginTx(txCtx, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO isolation_rows (id) VALUES (1)"); err != nil {
					t.Error(err)
				}
				cancel()
				for range 2 {
					if err := tx.Commit(ctx); !errors.Is(err, context.Canceled) && !errors.Is(err, sql.ErrTxDone) {
						t.Errorf("Commit = %v, want context.Canceled or sql.ErrTxDone", err)
					}
				}
			}
			if n := queryInt(t, b.db, "SELECT COUNT(*) FROM isolation_rows"); n != 0 {
				t.Errorf("%d rows, want none", n)
			}
			if got := sessionIsolation(t, b.id, b.db); got != want {
				t.Errorf("the connection runs at %s, want the default %s", got, want)
			}
		})
	}
}

// TestRefusedSnapshotLeavesTheConnectionUsable: on a SQL Server database that
// does not allow snapshot isolation, a snapshot transaction fails at its first
// statement; the connection then runs ordinary statements again.
func TestRefusedSnapshotLeavesTheConnectionUsable(t *testing.T) {
	ctx := context.Background()
	db := openMSSQLSnapshot(t, false, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1}))
	execAll(t, db, "CREATE TABLE snapshot_rows (id INT PRIMARY KEY)")

	tx, err := db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoSnapshot})
	if err == nil {
		if _, err = tx.ExecContext(ctx, "INSERT INTO snapshot_rows (id) VALUES (0)"); err == nil {
			t.Error("a statement ran under a snapshot the database does not allow")
		}
		_ = tx.Rollback(ctx)
	}
	for _, stmt := range []string{
		"INSERT INTO snapshot_rows (id) VALUES (1)",
		"INSERT INTO snapshot_rows (id) VALUES (2)",
		"INSERT INTO snapshot_rows (id) VALUES (3)",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Errorf("after the refused snapshot: %s: %v", stmt, err)
		}
	}
	if got := sessionIsolation(t, conformance.BackendMSSQL, db); got != "2" {
		t.Errorf("transaction_isolation_level = %s, want 2 (read committed)", got)
	}
}
