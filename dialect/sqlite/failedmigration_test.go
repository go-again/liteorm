package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// TestFailedMigrationKeepsMemory: the connection of a failed migration is closed, which
// takes its settings away, unless the database would be gone with it.
func TestFailedMigrationKeepsMemory(t *testing.T) {
	ctx := context.Background()
	local := func(dsn string, opts ...liteorm.Option) func(t *testing.T) *liteorm.DB {
		return func(t *testing.T) *liteorm.DB {
			db, err := sqlite.Open(ctx, dsn, opts...)
			if err != nil {
				t.Fatal(err)
			}
			return db
		}
	}
	one := liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1})
	for name, c := range map[string]struct {
		open func(t *testing.T) *liteorm.DB
		kept bool
	}{
		"file":         {local(filepath.Join(t.TempDir(), "app.db"), one), false},
		"memory":       {local(":memory:"), false},
		"memory, one":  {local(":memory:", one), false},
		"memory, URI":  {local("file::memory:", one), false},
		"shared cache": {local("file:fm_shared?mode=memory&cache=shared", one), true},
		"memory of a program": {func(t *testing.T) *liteorm.DB {
			pool, err := sql.Open(gosqlite.DriverName, ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			return sqlite.WrapDB(pool)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			db := c.open(t)
			t.Cleanup(func() { _ = db.Close() })
			execAllSQLite(t, db, "PRAGMA foreign_keys=ON", "CREATE TABLE fm_rows (id INTEGER)", "INSERT INTO fm_rows VALUES (1)")
			_, err := migrate.New(db).Up(ctx, []migrate.Migration{{Version: 1, Name: "broken", UpNoTx: true, Up: "PRAGMA foreign_keys=OFF; INSERT INTO nowhere VALUES (1);"}})
			if err == nil || strings.Contains(err.Error(), "the connection is kept") != c.kept {
				t.Errorf("Up = %v; want it to say that the connection is kept: %v", err, c.kept)
			}
			if rows, err := query.Raw[int64](ctx, db, "SELECT id FROM fm_rows"); err != nil || len(rows) != 1 {
				t.Errorf("the table has %v, %v; want its row", rows, err)
			}
			if on, err := query.Raw[int64](ctx, db, "PRAGMA foreign_keys"); err != nil || (on[0] == 1) == c.kept {
				t.Errorf("foreign_keys = %v, %v; connection kept: %v", on, err, c.kept)
			}
		})
	}
}
