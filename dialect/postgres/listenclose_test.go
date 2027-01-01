package postgres_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
)

// openSingleConn opens the test database with a pool of one connection, so a
// Listener that keeps a place in the pool blocks the next statement.
func openSingleConn(t *testing.T) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres listener tests")
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := postgres.Open(t.Context(), dsn+sep+"pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { within(t, "Close of the database", 10*time.Second, func() { _ = db.Close() }) })
	return db
}

// wantConnFree fails the test if db's one connection is still taken.
func wantConnFree(t *testing.T, db *liteorm.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := db.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("the Listener holds the pool's connection: %v", err)
	}
}

func TestListenerAfterClose(t *testing.T) {
	ctx := context.Background()
	db := openSingleConn(t)
	l, err := postgres.Listen(ctx, db, "listener_after_close")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := l.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	for name, call := range map[string]func() error{
		"Add":     func() error { return l.Add(ctx, "other") },
		"Remove":  func() error { return l.Remove(ctx, "listener_after_close") },
		"Receive": func() error { _, err := l.Receive(ctx); return err },
	} {
		if err := call(); !errors.Is(err, postgres.ErrListenerClosed) {
			t.Errorf("%s after Close = %v, want ErrListenerClosed", name, err)
		}
	}
	wantConnFree(t, db)
}

// TestListenerCloseDuringReceive: Close from other goroutines ends a blocked
// Receive.
func TestListenerCloseDuringReceive(t *testing.T) {
	ctx := context.Background()
	db := openSingleConn(t)
	for i := range 20 {
		l, err := postgres.Listen(ctx, db, "listener_close_receive")
		if err != nil {
			t.Fatal(err)
		}
		received := make(chan error, 1)
		go func() {
			_, err := l.Receive(ctx)
			received <- err
		}()
		if i%2 == 0 {
			time.Sleep(5 * time.Millisecond) // let Receive block
		}
		var closers sync.WaitGroup
		for range 3 {
			closers.Go(func() {
				if err := l.Close(ctx); err != nil {
					t.Errorf("Close: %v", err)
				}
			})
		}
		select {
		case err := <-received:
			if !errors.Is(err, postgres.ErrListenerClosed) {
				t.Fatalf("Receive ended by Close = %v, want ErrListenerClosed", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not end the blocked Receive")
		}
		closers.Wait()
		wantConnFree(t, db)
	}
}

// TestListenerRefusesConcurrentUse: a second call while Receive is blocked
// returns an error rather than waiting for a notification, and Receive goes on.
func TestListenerRefusesConcurrentUse(t *testing.T) {
	ctx := context.Background()
	db := openSingleConn(t)
	notifier := openSingleConn(t)
	l, err := postgres.Listen(ctx, db, "listener_busy")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close(ctx) }()
	received := make(chan postgres.Notification, 1)
	go func() {
		n, err := l.Receive(ctx)
		if err != nil {
			t.Errorf("Receive: %v", err)
		}
		received <- n
	}()
	time.Sleep(50 * time.Millisecond)
	if err := l.Add(ctx, "other"); err == nil || errors.Is(err, postgres.ErrListenerClosed) {
		t.Errorf("Add during Receive = %v, want an error saying the Listener is in use", err)
	}
	if err := postgres.Notify(ctx, notifier, "listener_busy", "hello"); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-received:
		if n.Payload != "hello" {
			t.Errorf("received %+v, want the payload hello", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notification")
	}
}

// TestListenerReceiveCanceled: a canceled Receive reports the context's error
// and leaves the Listener usable.
func TestListenerReceiveCanceled(t *testing.T) {
	ctx := context.Background()
	db := openSingleConn(t)
	l, err := postgres.Listen(ctx, db, "listener_canceled")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close(ctx) }()
	rctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := l.Receive(rctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Receive = %v, want context.DeadlineExceeded", err)
	}
	if err := l.Add(ctx, "listener_canceled_more"); err != nil {
		t.Errorf("Add after a canceled Receive: %v", err)
	}
}

// TestListenerConnectionLost: when the server ends the Listener's connection, Receive
// returns an error that isn't the one of a Listener the program closed, every later call
// does too, and Close returns.
func TestListenerConnectionLost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db := openSingleConn(t)
	for _, during := range []bool{true, false} {
		l, err := postgres.Listen(ctx, db, "listener_lost")
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		if err := db.QueryRow(ctx, "SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND query = 'LISTEN \"listener_lost\"'").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		end := func() error { _, err := db.Exec(ctx, "SELECT pg_terminate_backend($1)", pid); return err }
		got := make(chan error, 1)
		if !during {
			if err := end(); err != nil {
				t.Fatal(err)
			}
		}
		go func() { _, err := l.Receive(ctx); got <- err }()
		if during {
			time.Sleep(50 * time.Millisecond)
			if err := end(); err != nil {
				t.Fatal(err)
			}
		}
		if err := <-got; err == nil || ctx.Err() != nil || errors.Is(err, postgres.ErrListenerClosed) {
			t.Errorf("Receive on a lost connection: %v", err)
		}
		if _, err := l.Receive(ctx); err == nil || ctx.Err() != nil || errors.Is(err, postgres.ErrListenerClosed) {
			t.Errorf("Receive again: %v", err)
		}
		if err := l.Add(ctx, "other"); err == nil || ctx.Err() != nil {
			t.Errorf("Add: %v", err)
		}
		if err := l.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
		if _, err := db.Exec(ctx, "SELECT 1"); err != nil {
			t.Errorf("the pool: %v", err)
		}
	}
}
