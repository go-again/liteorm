package conformance

import (
	"context"
	"os"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
)

// poolOpeners open each server backend with the given options, skipping a
// backend whose DSN is not set.
var poolOpeners = []struct {
	id   BackendID
	env  string
	open func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error)
}{
	{BackendPostgres, "LITEORM_PG_DSN", postgres.Open},
	{BackendMySQL, "LITEORM_MYSQL_DSN", mysql.Open},
	{BackendMariaDB, "LITEORM_MARIADB_DSN", mysql.Open},
	{BackendMSSQL, "LITEORM_MSSQL_DSN", mssql.Open},
}

// TestWithPool_Live: WithPool sizes the pool of every server backend. The
// open-connection cap shows in the pool statistics. On Postgres the lifetime
// reaches the pgx pool; on the database/sql backends the idle cap closes the
// connections released beyond it.
func TestWithPool_Live(t *testing.T) {
	ctx := context.Background()
	for _, b := range poolOpeners {
		t.Run(string(b.id), func(t *testing.T) {
			dsn := os.Getenv(b.env)
			if dsn == "" {
				t.Skipf("set %s to run the %s pool scenario", b.env, b.id)
			}
			db, err := b.open(ctx, dsn, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 7, MaxIdle: 1, MaxLifetime: time.Minute}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			s, ok := db.Stats()
			if !ok {
				t.Fatal("no pool statistics")
			}
			if s.MaxOpenConnections != 7 {
				t.Fatalf("MaxOpenConnections = %d, want 7", s.MaxOpenConnections)
			}
			if pool, ok := postgres.Pool(db); ok {
				if got := pool.Config().MaxConnLifetime; got != time.Minute {
					t.Fatalf("MaxConnLifetime = %v, want 1m", got)
				}
				return
			}
			// Hold three connections at once, then release them: with an idle
			// cap of 1, two of them close.
			before := s.MaxIdleClosed
			if err := db.RunPinned(ctx, func(*liteorm.DB) error {
				return db.RunPinned(ctx, func(*liteorm.DB) error {
					return db.RunPinned(ctx, func(*liteorm.DB) error { return nil })
				})
			}); err != nil {
				t.Fatal(err)
			}
			s, _ = db.Stats()
			if got := s.MaxIdleClosed - before; got < 2 {
				t.Fatalf("MaxIdleClosed grew by %d after releasing 3 connections with an idle cap of 1, want at least 2", got)
			}
		})
	}
}
