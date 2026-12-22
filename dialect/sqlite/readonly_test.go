package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// sqliteReadOnly is SQLITE_READONLY, the primary result code of a write the
// connection refuses.
const sqliteReadOnly = 8

// isReadOnlyErr reports whether err is the normalized ErrReadOnly with the
// driver's SQLITE_READONLY still reachable beneath it.
func isReadOnlyErr(err error) bool {
	var co interface{ Code() int }
	return errors.Is(err, liteorm.ErrReadOnly) && errors.As(err, &co) && co.Code() == sqliteReadOnly
}

func openReadOnlyTest(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "ro.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(context.Background(), "CREATE TABLE ro (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestReadOnlyTxRefusesWrites: a write inside a ReadOnly transaction fails
// with ErrReadOnly over SQLITE_READONLY, reads still work, and a nested savepoint ending does
// not lift the restriction.
func TestReadOnlyTxRefusesWrites(t *testing.T) {
	ctx := context.Background()
	db := openReadOnlyTest(t)
	tx, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.QueryContext(ctx, "SELECT n FROM ro"); err != nil {
		t.Fatalf("read in a read-only transaction: %v", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)"); !isReadOnlyErr(err) {
		t.Fatalf("write in a read-only transaction: err = %v, want ErrReadOnly over SQLITE_READONLY", err)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)"); !isReadOnlyErr(err) {
		t.Fatalf("write after a nested savepoint: err = %v, want ErrReadOnly over SQLITE_READONLY", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestReadOnlyTxRestoresConnection: once a ReadOnly transaction commits or
// rolls back, its connection accepts writes again, both on a pinned connection
// and on the one connection of a pool capped at one.
func TestReadOnlyTxRestoresConnection(t *testing.T) {
	ctx := context.Background()
	end := map[string]func(*liteorm.BoundTx) error{
		"commit":   func(tx *liteorm.BoundTx) error { return tx.Commit(ctx) },
		"rollback": func(tx *liteorm.BoundTx) error { return tx.Rollback(ctx) },
		"failed write then rollback": func(tx *liteorm.BoundTx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)"); err == nil {
				t.Error("write in a read-only transaction succeeded")
			}
			return tx.Rollback(ctx)
		},
	}
	for name, finish := range end {
		t.Run("pinned/"+name, func(t *testing.T) {
			db := openReadOnlyTest(t)
			err := db.RunPinned(ctx, func(p *liteorm.DB) error {
				tx, err := p.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
				if err != nil {
					return err
				}
				if err := finish(tx); err != nil {
					return err
				}
				_, err = p.ExecContext(ctx, "INSERT INTO ro (n) VALUES (2)")
				return err
			})
			if err != nil {
				t.Fatalf("write on the pinned connection after the read-only transaction: %v", err)
			}
		})
		t.Run("pool/"+name, func(t *testing.T) {
			db := openReadOnlyTest(t)
			g, ok := sqlite.Native(db)
			if !ok {
				t.Fatal("not a gosqlite-backed session")
			}
			g.SetMaxOpenConns(1)
			tx, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := finish(tx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO ro (n) VALUES (2)"); err != nil {
				t.Fatalf("write on the pool after the read-only transaction: %v", err)
			}
		})
	}
}

// TestReadOnlyTxKeepsQueryOnlyConnection: a connection the caller made
// query-only stays query-only after a ReadOnly transaction on it ends.
func TestReadOnlyTxKeepsQueryOnlyConnection(t *testing.T) {
	ctx := context.Background()
	db := openReadOnlyTest(t)
	err := db.RunPinned(ctx, func(p *liteorm.DB) error {
		if _, err := p.ExecContext(ctx, "PRAGMA query_only = 1"); err != nil {
			return err
		}
		defer func() { _, _ = p.ExecContext(ctx, "PRAGMA query_only = 0") }()
		tx, err := p.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		if _, err := p.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)"); !isReadOnlyErr(err) {
			t.Errorf("write after the transaction: err = %v, want ErrReadOnly over SQLITE_READONLY", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestReadOnlyTxCancelledContext: a ReadOnly transaction whose context is
// cancelled before it ends still leaves its connection writable once it is
// rolled back.
func TestReadOnlyTxCancelledContext(t *testing.T) {
	db := openReadOnlyTest(t)
	g, ok := sqlite.Native(db)
	if !ok {
		t.Fatal("not a gosqlite-backed session")
	}
	g.SetMaxOpenConns(1)
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = tx.Rollback(ctx) // the transaction may already be rolled back by the cancellation
	if _, err := db.ExecContext(context.Background(), "INSERT INTO ro (n) VALUES (1)"); err != nil {
		t.Fatalf("write after a cancelled read-only transaction: %v", err)
	}
}
