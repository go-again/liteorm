package postgres

import (
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// TestWithPool_PgxConfig: WithPool reaches the pgx pool configuration Open
// builds the pool from — maxOpen as MaxConns, capped at pgx's int32 range, and
// maxLifetime as MaxConnLifetime — and a zero value keeps what the DSN set.
func TestWithPool_PgxConfig(t *testing.T) {
	parse := func() *pgxpool.Config {
		t.Helper()
		cfg, err := pgxpool.ParseConfig("postgres://u@localhost/x?pool_max_conns=9&pool_max_conn_lifetime=1h")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	cfg := parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(5, 2, time.Minute))
	if cfg.MaxConns != 5 || cfg.MaxConnLifetime != time.Minute {
		t.Fatalf("MaxConns = %d, MaxConnLifetime = %v, want 5 and 1m", cfg.MaxConns, cfg.MaxConnLifetime)
	}

	cfg = parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(0, 0, 0))
	if cfg.MaxConns != 9 || cfg.MaxConnLifetime != time.Hour {
		t.Fatalf("zero values: MaxConns = %d, MaxConnLifetime = %v, want the DSN's 9 and 1h", cfg.MaxConns, cfg.MaxConnLifetime)
	}

	cfg = parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(math.MaxInt, 0, 0))
	if cfg.MaxConns != math.MaxInt32 {
		t.Fatalf("MaxConns = %d, want it capped at %d", cfg.MaxConns, math.MaxInt32)
	}
}
