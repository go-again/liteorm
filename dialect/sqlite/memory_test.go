package sqlite_test

import (
	"context"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

func openMemory(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func countRows(t *testing.T, ctx context.Context, q liteorm.Querier, table string) int {
	t.Helper()
	rows, err := q.QueryContext(ctx, "SELECT count(*) FROM "+table)
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	defer rows.Close()
	var n int
	if !rows.Next() {
		t.Fatalf("count %s: no row", table)
	}
	if err := rows.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestMemory_SharedAcrossPool: every pooled connection of an in-memory handle
// sees the same database — a table created on one connection is readable from
// another, outside and inside a transaction held open on a third.
func TestMemory_SharedAcrossPool(t *testing.T) {
	ctx := context.Background()
	db := openMemory(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	// A second, distinct connection held for the test, so the reads below cannot
	// reuse the one that created the table.
	if err := db.RunPinned(ctx, func(pinned *liteorm.DB) error {
		if n := countRows(t, ctx, pinned, "t"); n != 1 {
			t.Errorf("second connection sees %d rows, want 1", n)
		}
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (2)`); err != nil {
			return err
		}
		if n := countRows(t, ctx, tx, "t"); n != 2 {
			t.Errorf("transaction sees %d rows, want 2", n)
		}
		// A read on another connection while the write transaction is open sees
		// the last committed state.
		if n := countRows(t, ctx, pinned, "t"); n != 1 {
			t.Errorf("concurrent reader sees %d rows, want 1", n)
		}
		if n := countRows(t, ctx, db, "t"); n != 1 {
			t.Errorf("pool reader during transaction sees %d rows, want 1", n)
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		if n := countRows(t, ctx, pinned, "t"); n != 2 {
			t.Errorf("after commit, second connection sees %d rows, want 2", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestMemory_PrivatePerHandle: two in-memory handles do not share a database.
func TestMemory_PrivatePerHandle(t *testing.T) {
	ctx := context.Background()
	a, b := openMemory(t), openMemory(t)
	if _, err := a.ExecContext(ctx, `CREATE TABLE only_a (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExecContext(ctx, `SELECT * FROM only_a`); err == nil {
		t.Fatal("second in-memory handle sees the first handle's table")
	}
}

// TestMemory_SurvivesPoolChurn: with no idle connections kept, every statement
// opens and closes a connection, yet the data stays for the handle's lifetime.
func TestMemory_SurvivesPoolChurn(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.OpenConfig(t.Context(), gosqlite.Config{Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, _ := sqlite.Native(db)
	g.SetMaxIdleConns(0)
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := db.ExecContext(ctx, `INSERT INTO t VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	if n := countRows(t, ctx, db, "t"); n != 5 {
		t.Fatalf("after churn: %d rows, want 5", n)
	}
	if s, _ := db.Stats(); s.OpenConnections != 0 {
		t.Fatalf("pool still holds %d connections; churn not exercised", s.OpenConnections)
	}
}

// TestMemory_ReleasedOnClose: Close releases the database cleanly, and a new
// in-memory handle starts empty.
func TestMemory_ReleasedOnClose(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE gone (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	db2 := openMemory(t)
	if _, err := db2.ExecContext(ctx, `SELECT * FROM gone`); err == nil {
		t.Fatal("re-opened in-memory database still has the closed handle's table")
	}
}

// TestMemory_OpenConfigModeMemory: OpenConfig with ModeMemory (no shared cache)
// is an in-memory database too, shared across the pool.
func TestMemory_OpenConfigModeMemory(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.OpenConfig(t.Context(), gosqlite.Config{Path: "scratch", Mode: gosqlite.ModeMemory, Pragmas: gosqlite.RecommendedPragmas()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := db.RunPinned(ctx, func(pinned *liteorm.DB) error {
		return db.RunPinned(ctx, func(other *liteorm.DB) error {
			_, err := other.ExecContext(ctx, `SELECT * FROM t`)
			return err
		})
	}); err != nil {
		t.Fatalf("table not visible on another connection: %v", err)
	}
}

// TestMemory_EncryptionRefused: at-rest encryption has nothing to protect in
// memory and refuses it.
func TestMemory_EncryptionRefused(t *testing.T) {
	if db, err := sqlite.OpenEncrypted(t.Context(), ":memory:", make([]byte, 32)); err == nil {
		_ = db.Close()
		t.Fatal("OpenEncrypted(:memory:) succeeded")
	}
}
