package postgres_test

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
)

// TestOpen_Unreachable: Open connects before returning, so a server that cannot
// be reached is an error from Open rather than from the first statement.
func TestOpen_Unreachable(t *testing.T) {
	// Reserve a local port and close it, so nothing listens there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := postgres.Open(ctx, "postgres://postgres:pw@"+addr+"/x?sslmode=disable&connect_timeout=5")
	if err == nil {
		_ = db.Close()
		t.Fatal("Open succeeded against an unreachable server")
	}
}

// TestOpenConfig_KeepsCallersConfig: OpenConfig sizes a copy, so the caller's
// configuration keeps its settings, and it refuses a nil one.
func TestOpenConfig_KeepsCallersConfig(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://u@localhost/x?pool_max_conns=9")
	if err != nil {
		t.Fatal(err)
	}
	dialed := errors.New("dialed")
	cfg.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) { return nil, dialed }
	_, err = postgres.OpenConfig(t.Context(), cfg, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 3}))
	if !errors.Is(err, dialed) {
		t.Errorf("OpenConfig = %v, want the error of the configuration's DialFunc", err)
	}
	if cfg.MaxConns != 9 {
		t.Errorf("OpenConfig changed the caller's MaxConns to %d", cfg.MaxConns)
	}
	if _, err := postgres.OpenConfig(t.Context(), nil); err == nil {
		t.Error("OpenConfig(nil) succeeded")
	}
}

// TestOpen_BadDSN: a DSN that does not parse is an error from Open.
func TestOpen_BadDSN(t *testing.T) {
	if _, err := postgres.Open(context.Background(), "postgres://%zz"); err == nil {
		t.Fatal("Open accepted a malformed DSN")
	}
}

// TestOpenConfig_Live: a pool configuration opens a database with its own settings
// and hooks, and WithPool overrides the settings.
func TestOpenConfig_Live(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the live Postgres tests")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 9
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET application_name = 'open_config'")
		return err
	}
	db, err := postgres.OpenConfig(t.Context(), cfg, liteorm.WithPool(liteorm.PoolLimits{MaxIdleTime: time.Minute}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var name string
	if err := db.QueryRowContext(t.Context(), "SHOW application_name").Scan(&name); err != nil || name != "open_config" {
		t.Errorf("application_name = %q, %v; want the one AfterConnect set", name, err)
	}
	pool, ok := postgres.Pool(db)
	if !ok {
		t.Fatal("no pool")
	}
	if got := pool.Config(); got.MaxConns != 9 || got.MaxConnIdleTime != time.Minute {
		t.Errorf("MaxConns, MaxConnIdleTime = %d, %v; want 9, 1m", got.MaxConns, got.MaxConnIdleTime)
	}
}
