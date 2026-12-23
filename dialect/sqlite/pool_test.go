package sqlite_test

import (
	"path/filepath"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
)

// TestWithPool_SizesSQLitePools: WithPool sizes the pool of a database opened
// in-process — over a file, in memory, or from a gosqlite.Config, whose own pool
// settings it overrides where its values are non-zero — and of a remote handle.
func TestWithPool_SizesSQLitePools(t *testing.T) {
	dir := t.TempDir()
	maxOpen := func(name string, db *liteorm.DB, err error, want int) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer func() { _ = db.Close() }()
		s, ok := db.Stats()
		if !ok {
			t.Fatalf("%s: no pool statistics", name)
		}
		if s.MaxOpenConnections != want {
			t.Errorf("%s: MaxOpenConnections = %d, want %d", name, s.MaxOpenConnections, want)
		}
	}

	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "file.db"), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 5, MaxIdle: 2, MaxLifetime: time.Minute}))
	maxOpen("file", db, err, 5)
	db, err = sqlite.Open(t.Context(), ":memory:", liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 4, MaxIdle: 1}))
	maxOpen("memory", db, err, 4)

	cfg := gosqlite.Config{Path: filepath.Join(dir, "cfg.db"), MaxOpenConns: 3}
	db, err = sqlite.OpenConfig(t.Context(), cfg, liteorm.WithPool(liteorm.PoolLimits{MaxIdle: 1}))
	maxOpen("config, zero maxOpen", db, err, 3)
	db, err = sqlite.OpenConfig(t.Context(), cfg, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 6}))
	maxOpen("config, maxOpen 6", db, err, 6)

	sdb, _, err := remotefake.Open(filepath.Join(dir, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	maxOpen("remote", sqlite.WrapDB(sdb, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 2, MaxIdle: 1})), nil, 2)
}
