package postgres_test

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
)

// TestListenerOwnConnection: listeners take nothing from the pool, not even from one of a
// single connection, DB.Close doesn't wait for them, and they go on after it. Their
// connections have had the hooks of the pool's configuration, and are gone after Close.
func TestListenerOwnConnection(t *testing.T) {
	const name = "listener_own"
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres listener tests")
	}
	ctx := context.Background()
	notifier, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer notifier.Close()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	var made, closed atomic.Int32
	cfg.BeforeConnect = func(_ context.Context, cc *pgx.ConnConfig) error {
		cc.RuntimeParams["application_name"] = name
		return nil
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		made.Add(1)
		_, err := c.Exec(ctx, "SET my.hook = 'ran'")
		return err
	}
	cfg.BeforeClose = func(*pgx.Conn) { closed.Add(1) }
	db, err := postgres.OpenConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var listeners []*postgres.Listener
	for range 3 {
		l, err := postgres.Listen(ctx, db, "listener_own")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close(ctx)
		listeners = append(listeners, l)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := liteorm.Transaction(short, db, func(tx *liteorm.Tx) error {
		_, err := tx.Exec(short, "SELECT 1")
		return err
	}); err != nil {
		t.Errorf("a transaction beside the listeners: %v", err)
	}
	if stats, _ := db.Stats(); stats.InUse != 0 || stats.OpenConnections != 1 || stats.MaxOpenConnections != 1 {
		t.Errorf("the pool: %+v", stats)
	}
	servers := func() int64 {
		return queryInt(t, notifier, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name = $1", name)
	}
	if n := servers(); n != 4 {
		t.Errorf("%d connections on the server, want the pool's and one for each listener", n)
	}

	within(t, "Close of the database", 5*time.Second, func() { _ = db.Close() })
	receive := func(l *postgres.Listener, payload string) {
		t.Helper()
		if err := postgres.Notify(ctx, notifier, "listener_own", payload); err != nil {
			t.Fatal(err)
		}
		if n, err := l.Receive(short); err != nil || n.Payload != payload {
			t.Errorf("received %+v, %v, want %q", n, err, payload)
		}
	}
	receive(listeners[0], "after Close")
	if err := listeners[0].Add(ctx, "listener_more"); err != nil {
		t.Errorf("Add after the database was closed: %v", err)
	}
	if _, err := postgres.Listen(short, db, "listener_own"); err == nil {
		t.Error("Listen works on a closed database")
	}
	for _, l := range listeners {
		if err := l.Close(ctx); err != nil {
			t.Error(err)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); servers() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections left on the server", servers())
		}
	}
	if made.Load() != 4 || closed.Load() != 4 {
		t.Errorf("AfterConnect ran %d times and BeforeClose %d, want 4 of each", made.Load(), closed.Load())
	}
}

// TestListenWaitsForThePool: Listen needs a connection of the pool for a moment, and gives
// up with its context.
func TestListenWaitsForThePool(t *testing.T) {
	db := openSingleConn(t)
	if err := db.RunPinned(t.Context(), func(*liteorm.DB) error {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := postgres.Listen(ctx, db, "listener_waits"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Listen on a pool without a free connection: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantConnFree(t, db)
}

// TestListenFails: a channel that can't be listened to leaves no connection open, and a
// session without a pool is refused.
func TestListenFails(t *testing.T) {
	db := openSingleConn(t)
	if l, err := postgres.Listen(t.Context(), db, ""); err == nil {
		_ = l.Close(t.Context())
		t.Error("the empty channel was taken")
	}
	err := liteorm.Transaction(t.Context(), db, func(tx *liteorm.Tx) error {
		_, err := postgres.Listen(t.Context(), tx, "c")
		return err
	})
	if !errors.Is(err, liteorm.ErrUnsupported) {
		t.Errorf("in a transaction: %v, want ErrUnsupported", err)
	}
	wantConnFree(t, db)
}
