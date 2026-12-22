package sqlite_test

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	sqlite "liteorm.org/dialect/sqlite"
)

// txLockOpeners opens a fresh database through each local entry point that
// applies the default transaction lock.
func txLockOpeners(t *testing.T) map[string]func() (*liteorm.DB, error) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return map[string]func() (*liteorm.DB, error){
		"Open": func() (*liteorm.DB, error) {
			return sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
		},
		"Open memory": func() (*liteorm.DB, error) {
			return sqlite.Open(t.Context(), ":memory:")
		},
		"OpenConfig": func() (*liteorm.DB, error) {
			return sqlite.OpenConfig(t.Context(), gosqlite.Config{
				Path:    filepath.Join(t.TempDir(), "a.db"),
				Pragmas: gosqlite.RecommendedPragmas(),
			})
		},
		"OpenEncrypted": func() (*liteorm.DB, error) {
			return sqlite.OpenEncrypted(t.Context(), filepath.Join(t.TempDir(), "a.db"), key)
		},
	}
}

// TestTransaction_ReadThenWriteUnderContention runs eight concurrent
// transactions that each read a counter and then write it back. Read-write
// transactions take the write lock when they begin, so each one waits its turn
// under the busy timeout instead of failing to upgrade a read snapshot, and no
// increment is lost.
func TestTransaction_ReadThenWriteUnderContention(t *testing.T) {
	ctx := context.Background()
	for name, open := range txLockOpeners(t) {
		t.Run(name, func(t *testing.T) {
			db, err := open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.ExecContext(ctx, "CREATE TABLE c (n INTEGER NOT NULL)"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO c (n) VALUES (0)"); err != nil {
				t.Fatal(err)
			}
			const workers = 8
			var start, done sync.WaitGroup
			start.Add(1)
			errs := make(chan error, workers)
			for range workers {
				done.Go(func() {
					start.Wait()
					errs <- liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
						var n int64
						rows, err := tx.QueryContext(ctx, "SELECT n FROM c")
						if err != nil {
							return err
						}
						for rows.Next() {
							if err := rows.Scan(&n); err != nil {
								_ = rows.Close()
								return err
							}
						}
						if err := rows.Close(); err != nil {
							return err
						}
						time.Sleep(time.Millisecond) // widen the read-to-write window
						_, err = tx.ExecContext(ctx, "UPDATE c SET n = ?", n+1)
						return err
					})
				})
			}
			start.Done()
			done.Wait()
			close(errs)
			failed := 0
			for err := range errs {
				if err != nil {
					failed++
					t.Log(err)
				}
			}
			if failed > 0 {
				t.Fatalf("%d/%d read-then-write transactions failed", failed, workers)
			}
			if n := scalarN(t, db, "SELECT n FROM c"); n != workers {
				t.Fatalf("counter = %d, want %d", n, workers)
			}
		})
	}
}

// TestTransaction_LockModes pins which transactions take the write lock at
// BEGIN: a read-write transaction does by default, so a second one waits for
// the first; a read-only transaction does not, so it begins while a writer is
// open; and an explicit Config.TxLock of "deferred" keeps BEGIN lock-free.
func TestTransaction_LockModes(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T, lock string) *liteorm.DB {
		db, err := sqlite.OpenConfig(t.Context(), gosqlite.Config{
			Path:    filepath.Join(t.TempDir(), "a.db"),
			Pragmas: gosqlite.RecommendedPragmas(),
			TxLock:  lock,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(ctx, "CREATE TABLE c (n INTEGER)"); err != nil {
			t.Fatal(err)
		}
		return db
	}
	// beginWhileWriting opens a writing transaction, then reports whether a
	// second transaction with opts begins within a short deadline.
	beginWhileWriting := func(t *testing.T, db *liteorm.DB, opts liteorm.TxOptions) bool {
		w, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = w.Rollback(ctx) }()
		if _, err := w.ExecContext(ctx, "INSERT INTO c (n) VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		bctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		tx, err := db.BeginTx(bctx, opts)
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, liteorm.ErrLockTimeout) {
				t.Fatalf("begin: %v", err)
			}
			return false
		}
		_ = tx.Rollback(ctx)
		return true
	}

	t.Run("default read-write waits", func(t *testing.T) {
		if beginWhileWriting(t, open(t, ""), liteorm.TxOptions{}) {
			t.Fatal("a read-write transaction began while another held the write lock")
		}
	})
	t.Run("read-only begins", func(t *testing.T) {
		if !beginWhileWriting(t, open(t, ""), liteorm.TxOptions{ReadOnly: true}) {
			t.Fatal("a read-only transaction waited for the writer")
		}
	})
	t.Run("explicit deferred begins", func(t *testing.T) {
		if !beginWhileWriting(t, open(t, "deferred"), liteorm.TxOptions{}) {
			t.Fatal("an explicit deferred transaction waited for the writer")
		}
	})
}

func scalarN(t *testing.T, db *liteorm.DB, q string) int64 {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var n int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	return n
}
