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
// builds the pool from — MaxOpen as MaxConns, capped at pgx's int32 range,
// MaxLifetime as MaxConnLifetime and MaxIdleTime as MaxConnIdleTime — and a zero
// field keeps what the DSN set.
func TestWithPool_PgxConfig(t *testing.T) {
	parse := func() *pgxpool.Config {
		t.Helper()
		cfg, err := pgxpool.ParseConfig("postgres://u@localhost/x?pool_max_conns=9&pool_max_conn_lifetime=1h&pool_max_conn_idle_time=5m")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	cfg := parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 5, MaxIdle: 2, MaxLifetime: time.Minute, MaxIdleTime: time.Second}))
	if cfg.MaxConns != 5 || cfg.MaxConnLifetime != time.Minute || cfg.MaxConnIdleTime != time.Second {
		t.Fatalf("MaxConns = %d, MaxConnLifetime = %v, MaxConnIdleTime = %v, want 5, 1m and 1s", cfg.MaxConns, cfg.MaxConnLifetime, cfg.MaxConnIdleTime)
	}

	cfg = parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(liteorm.PoolLimits{}))
	if cfg.MaxConns != 9 || cfg.MaxConnLifetime != time.Hour || cfg.MaxConnIdleTime != 5*time.Minute {
		t.Fatalf("zero values: MaxConns = %d, MaxConnLifetime = %v, MaxConnIdleTime = %v, want the DSN's 9, 1h and 5m", cfg.MaxConns, cfg.MaxConnLifetime, cfg.MaxConnIdleTime)
	}

	cfg = parse()
	liteorm.New(&conn{cfg: cfg}, sqlgen.Postgres, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: math.MaxInt}))
	if cfg.MaxConns != math.MaxInt32 {
		t.Fatalf("MaxConns = %d, want it capped at %d", cfg.MaxConns, math.MaxInt32)
	}
}
