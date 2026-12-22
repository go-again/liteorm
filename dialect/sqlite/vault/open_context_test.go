package vault_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/vault"
)

// TestOpen_DoneContext: every vault opener given a context that is already
// done fails with an error matching it, and creates no container, working copy
// or journal file. A live context opens the container as before.
func TestOpen_DoneContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	key := make([]byte, 32)
	cases := []struct {
		name string
		open func(ctx context.Context, path string) (*liteorm.DB, error)
	}{
		{"live", func(ctx context.Context, path string) (*liteorm.DB, error) { return vault.Open(ctx, path) }},
		{"live encrypted", func(ctx context.Context, path string) (*liteorm.DB, error) {
			return vault.OpenConfig(ctx, gosqlite.Config{Path: path}, vault.Options{Level: vault.CompressionBest, Key: key})
		}},
		{"snapshot", func(ctx context.Context, path string) (*liteorm.DB, error) { return vault.OpenSnapshot(ctx, path) }},
		{"snapshot config", func(ctx context.Context, path string) (*liteorm.DB, error) {
			return vault.OpenSnapshotConfig(ctx, gosqlite.Config{Path: path}, vault.Options{TempDir: filepath.Dir(path)})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "app.db.vault")
			db, err := c.open(ctx, path)
			if err == nil {
				_ = db.Close()
				t.Fatal("open with a cancelled context succeeded, want an error")
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want it to match context.Canceled", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				t.Errorf("file left behind: %s", e.Name())
			}

			db, err = c.open(t.Context(), path)
			if err != nil {
				t.Fatalf("open with a live context: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
