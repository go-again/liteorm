package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"gosqlite.org/vfs"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// closeKinds opens one handle of each kind whose Close does more than close a
// pool, and a plain file.
var closeKinds = map[string]func(t *testing.T) (*liteorm.DB, error){
	"file": func(t *testing.T) (*liteorm.DB, error) {
		return sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "c.db"))
	},
	"memory": func(t *testing.T) (*liteorm.DB, error) { return sqlite.Open(t.Context(), ":memory:") },
	"encrypted": func(t *testing.T) (*liteorm.DB, error) {
		return sqlite.OpenEncrypted(t.Context(), filepath.Join(t.TempDir(), "e.db"), make([]byte, 32))
	},
}

// TestClose_Concurrent: Close may be called from several goroutines at once,
// while others use the handle, and again afterwards; every call returns nil.
func TestClose_Concurrent(t *testing.T) {
	for name, open := range closeKinds {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for range 10 {
				db, err := open(t)
				if err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				errs := make([]error, 4)
				start := make(chan struct{})
				for i := range errs {
					wg.Go(func() { <-start; errs[i] = db.Close() })
					wg.Go(func() {
						<-start
						// The accessors only read the handle: no statement holds the
						// database open against Close.
						sqlite.SQLDB(db)
						sqlite.Native(db)
						db.Stats()
					})
				}
				close(start)
				wg.Wait()
				if err := errors.Join(append(errs, db.Close())...); err != nil {
					t.Fatalf("Close: %v", err)
				}
				if _, err := db.ExecContext(ctx, "SELECT 1"); err == nil {
					t.Error("a closed handle ran a statement")
				}
			}
		})
	}
}

// TestClose_ThenUse: operations that take a connection of a closed database
// fail with an error.
func TestClose_ThenUse(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := sqlite.Pin(ctx, db); err == nil {
		t.Error("Pin on a closed handle succeeded")
	}
	if _, _, _, err := sqlite.PinConn(ctx, db); err == nil {
		t.Error("PinConn on a closed handle succeeded")
	}
	if raw, ok := sqlite.SQLDB(db); !ok || raw == nil {
		t.Errorf("SQLDB on a closed handle = %v, %v", raw, ok)
	} else if err := raw.PingContext(ctx); err == nil {
		t.Error("the closed handle's *sql.DB answered")
	}
}

// TestClose_InUse: closing a database while a transaction holds a connection
// leaves the transaction working. On a file Close succeeds; a database in a VFS
// of its own reports vfs.ErrInUse until the transaction has ended, and then
// closes. A further Close returns nil.
func TestClose_InUse(t *testing.T) {
	for name, open := range closeKinds {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, err := open(t)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "CREATE TABLE t (x INTEGER)"); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var want error
			if name != "file" {
				want = vfs.ErrInUse
			}
			for range 2 {
				if err := db.Close(); !errors.Is(err, want) {
					t.Fatalf("Close with a transaction open = %v, want %v", err, want)
				}
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err != nil {
				t.Errorf("the open transaction after Close: %v", err)
			}
			if n := countRows(t, ctx, tx, "t"); n != 1 {
				t.Errorf("the open transaction sees %d rows, want 1", n)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit after Close: %v", err)
			}
			for range 2 {
				if err := db.Close(); err != nil {
					t.Errorf("Close once the transaction ended: %v", err)
				}
			}
		})
	}
}
