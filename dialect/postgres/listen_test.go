package postgres_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect/postgres"
)

// TestListenerCloseUnlistens pins the pool to one connection, so the Listener's
// connection is the one every later statement and Listener gets back: after
// Close it must carry no LISTEN registration, and neither a notification that
// was pending when the Listener closed nor a later one on its channel may reach
// a new Listener.
func TestListenerCloseUnlistens(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres listener tests")
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, dsn+sep+"pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	notifier, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { notifier.Close() })

	l, err := postgres.Listen(ctx, db, "listen_closed")
	if err != nil {
		t.Fatal(err)
	}
	// Sent while l is subscribed and never received: it is in flight to l's
	// connection when Close runs.
	if err := postgres.Notify(ctx, notifier, "listen_closed", "pending"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := l.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}

	rows, err := db.QueryContext(ctx, "SELECT count(*) FROM pg_listening_channels()")
	if err != nil {
		t.Fatal(err)
	}
	var listening int
	if !rows.Next() {
		t.Fatal("no row")
	}
	if err := rows.Scan(&listening); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	if listening != 0 {
		t.Fatalf("pooled connection still listens on %d channel(s) after Close", listening)
	}

	if err := postgres.Notify(ctx, notifier, "listen_closed", "after"); err != nil {
		t.Fatal(err)
	}
	l2, err := postgres.Listen(ctx, db, "listen_other")
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close(ctx)
	rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if n, err := l2.Receive(rctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("new Listener received %+v (err %v) from a channel it never subscribed to", n, err)
	}
}
