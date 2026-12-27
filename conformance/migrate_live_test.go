package conformance_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// migrateServer is a live server backend with transactional DDL, on which the
// migration runner serializes concurrent runners and rolls failed steps back.
type migrateServer struct {
	id   conformance.BackendID
	open func() (*liteorm.DB, error)
	// slow is a CREATE TABLE … AS (or SELECT … INTO) statement, with a %d for
	// the table suffix, that takes long enough to widen the window in which
	// runners overlap.
	slow string
}

// migrateServers returns the Postgres and SQL Server backends whose DSN is set.
func migrateServers(t *testing.T) []migrateServer {
	t.Helper()
	ctx := context.Background()
	var out []migrateServer
	if dsn := os.Getenv("LITEORM_PG_DSN"); dsn != "" {
		out = append(out, migrateServer{
			id:   conformance.BackendPostgres,
			open: func() (*liteorm.DB, error) { return postgres.Open(ctx, dsn) },
			slow: "CREATE TABLE mr_slow_%d AS SELECT g AS x FROM generate_series(1, 20000) g",
		})
	}
	if dsn := os.Getenv("LITEORM_MSSQL_DSN"); dsn != "" {
		out = append(out, migrateServer{
			id:   conformance.BackendMSSQL,
			open: func() (*liteorm.DB, error) { return mssql.Open(ctx, dsn) },
			slow: "SELECT TOP (20000) ROW_NUMBER() OVER (ORDER BY (SELECT NULL)) AS x INTO mr_slow_%d FROM sys.all_objects a CROSS JOIN sys.all_objects b",
		})
	}
	if len(out) == 0 {
		t.Skip("set LITEORM_PG_DSN or LITEORM_MSSQL_DSN to run the live migration scenarios")
	}
	return out
}

// dropMigrateTables removes every table the live migration scenarios create.
func dropMigrateTables(t *testing.T, db *liteorm.DB, versions int) {
	t.Helper()
	stmts := []string{"DROP TABLE IF EXISTS mr_ledger", "DROP TABLE IF EXISTS mr_applied", "DROP TABLE IF EXISTS mr_rb", "DROP TABLE IF EXISTS mr_pin"}
	for v := 1; v <= versions; v++ {
		stmts = append(stmts, fmt.Sprintf("DROP TABLE IF EXISTS mr_slow_%d", v))
	}
	mustExec(t, db, stmts...)
}

// serverTableExists reports whether the connected schema has a table name.
func serverTableExists(t *testing.T, db *liteorm.DB, name string) bool {
	t.Helper()
	type cnt struct {
		N int64 `db:"n"`
	}
	out, err := query.Raw[cnt](context.Background(), db, "SELECT count(*) AS n FROM information_schema.tables WHERE table_name = '"+name+"'")
	if err != nil {
		t.Fatal(err)
	}
	return out[0].N > 0
}

// TestMigrateConcurrentRunnersServer: runners on separate pools against one
// fresh Postgres or SQL Server database serialize on the ledger, from its
// creation and seeding on; each version is applied exactly once, and no runner
// sees a dirty ledger, a lock error or a deadlock.
func TestMigrateConcurrentRunnersServer(t *testing.T) {
	const (
		runners    = 4
		versions   = 6
		iterations = 5
	)
	for _, srv := range migrateServers(t) {
		t.Run(string(srv.id), func(t *testing.T) {
			var migs []migrate.Migration
			for v := 1; v <= versions; v++ {
				up := fmt.Sprintf("INSERT INTO mr_applied (v) VALUES (%d);\n", v) + fmt.Sprintf(srv.slow, v) + ";\n"
				if v == 1 {
					up = "CREATE TABLE mr_applied (v INT NOT NULL);\n" + up
				}
				migs = append(migs, migrate.Migration{Version: uint64(v), Name: fmt.Sprint("v", v), Up: up})
			}
			admin, err := srv.open()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				dropMigrateTables(t, admin, versions)
				_ = admin.Close()
			})

			for it := range iterations {
				dropMigrateTables(t, admin, versions)
				dbs := make([]*liteorm.DB, runners)
				for i := range dbs {
					if dbs[i], err = srv.open(); err != nil {
						t.Fatal(err)
					}
				}
				var wg sync.WaitGroup
				start := make(chan struct{}) // release every runner at once so they overlap
				counts := make([]int, runners)
				errs := make([]error, runners)
				for i, db := range dbs {
					wg.Go(func() {
						<-start
						// One attempt only: a retry would hide a lock ordering
						// that deadlocks or times out.
						m := migrate.New(db, migrate.WithLedgerTable("mr_ledger"), migrate.WithRetryPolicy(liteorm.RetryPolicy{MaxAttempts: 1}))
						counts[i], errs[i] = m.Up(context.Background(), slices.Clone(migs))
					})
				}
				close(start)
				wg.Wait()
				for _, db := range dbs {
					_ = db.Close()
				}
				total := 0
				for i := range runners {
					if errs[i] != nil {
						t.Fatalf("iteration %d: runner %d: %v", it, i, errs[i])
					}
					total += counts[i]
				}
				if total != versions {
					t.Fatalf("iteration %d: runners applied %d steps in total, want %d", it, total, versions)
				}
				type row struct {
					N        int64 `db:"n"`
					Distinct int64 `db:"d"`
				}
				out, err := query.Raw[row](context.Background(), admin, "SELECT count(*) AS n, count(DISTINCT v) AS d FROM mr_applied")
				if err != nil {
					t.Fatal(err)
				}
				if out[0].N != versions || out[0].Distinct != versions {
					t.Fatalf("iteration %d: applied log has %d rows (%d distinct), want %d", it, out[0].N, out[0].Distinct, versions)
				}
				wantVersion(t, migrate.New(admin, migrate.WithLedgerTable("mr_ledger")), versions, false)
			}
		})
	}
}

// TestMigrateStepRollsBackServer: on Postgres and SQL Server a step that fails
// part way is rolled back whole, DDL included, and the ledger stays clean at
// the previous version.
func TestMigrateStepRollsBackServer(t *testing.T) {
	ctx := context.Background()
	for _, srv := range migrateServers(t) {
		t.Run(string(srv.id), func(t *testing.T) {
			db, err := srv.open()
			if err != nil {
				t.Fatal(err)
			}
			dropMigrateTables(t, db, 0)
			t.Cleanup(func() {
				dropMigrateTables(t, db, 0)
				_ = db.Close()
			})

			m := migrate.New(db, migrate.WithLedgerTable("mr_ledger"))
			bad := []migrate.Migration{{Version: 1, Name: "bad", Up: "CREATE TABLE mr_rb (a INT);\nINSERT INTO mr_missing (a) VALUES (1);"}}
			if n, err := m.Up(ctx, bad); err == nil || n != 0 {
				t.Fatalf("Up = %d, %v; want 0 and an error", n, err)
			}
			wantVersion(t, m, 0, false)
			if serverTableExists(t, db, "mr_rb") {
				t.Fatal("mr_rb exists after its step rolled back")
			}
			fixed := []migrate.Migration{{Version: 1, Name: "fixed", Up: "CREATE TABLE mr_rb (a INT);"}}
			if n, err := m.Up(ctx, fixed); err != nil || n != 1 {
				t.Fatalf("corrected Up = %d, %v; want 1", n, err)
			}
			wantVersion(t, m, 1, false)
		})
	}
}

// TestMigrateNoTxStepPinnedServer: a no-transaction step runs all its
// statements on one connection of the pool, so a session-scoped temporary
// table created by its first statement is visible to the later ones.
func TestMigrateNoTxStepPinnedServer(t *testing.T) {
	ctx := context.Background()
	temp := map[conformance.BackendID]struct{ create, name string }{
		conformance.BackendPostgres: {"CREATE TEMP TABLE mr_tmp (a INT)", "mr_tmp"},
		conformance.BackendMSSQL:    {"CREATE TABLE #mr_tmp (a INT)", "#mr_tmp"},
	}
	for _, srv := range migrateServers(t) {
		t.Run(string(srv.id), func(t *testing.T) {
			db, err := srv.open()
			if err != nil {
				t.Fatal(err)
			}
			dropMigrateTables(t, db, 0)
			t.Cleanup(func() {
				dropMigrateTables(t, db, 0)
				_ = db.Close()
			})
			mustExec(t, db, "CREATE TABLE mr_pin (a INT)")

			tmp := temp[srv.id]
			step := tmp.create + ";\nINSERT INTO " + tmp.name + " (a) VALUES (7);\nINSERT INTO mr_pin (a) SELECT a FROM " + tmp.name + ";\nDROP TABLE " + tmp.name + ";"
			m := migrate.New(db, migrate.WithLedgerTable("mr_ledger"))
			if _, err := m.Up(ctx, []migrate.Migration{{Version: 1, Name: "pin", Up: step, UpNoTx: true}}); err != nil {
				t.Fatalf("no-transaction step: %v", err)
			}
			wantVersion(t, m, 1, false)
			type cnt struct {
				N int64 `db:"n"`
			}
			out, err := query.Raw[cnt](ctx, db, "SELECT count(*) AS n FROM mr_pin WHERE a = 7")
			if err != nil || out[0].N != 1 {
				t.Fatalf("mr_pin rows with a = 7: %v, %v; want 1", out, err)
			}
		})
	}
}
