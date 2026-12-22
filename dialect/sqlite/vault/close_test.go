package vault_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"gosqlite.org/vfs"
	"liteorm.org/dialect/sqlite/vault"
)

// TestClose_InUse: a vault can't be released while a transaction holds a
// connection; Close says so, the transaction still commits, and Close then
// succeeds.
func TestClose_InUse(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "in-use.vault")
	db, err := vault.Open(ctx, path)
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
	if err := db.Close(); !errors.Is(err, vfs.ErrInUse) {
		t.Fatalf("Close with a transaction open = %v, want vfs.ErrInUse", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close once the transaction ended: %v", err)
	}
	db, err = vault.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "INSERT INTO t VALUES (2)"); err != nil {
		t.Errorf("the reopened vault lost the table: %v", err)
	}
}
