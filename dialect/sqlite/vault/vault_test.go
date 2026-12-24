package vault_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	gvault "gosqlite.org/vfs/vault"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/vault"
)

func write(t *testing.T, db *liteorm.DB, body string, n int) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	for range n {
		if _, err := db.ExecContext(ctx, `INSERT INTO t (body) VALUES (?)`, body); err != nil {
			t.Fatal(err)
		}
	}
}

func count(t *testing.T, db *liteorm.DB) int {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT count(*) FROM t`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var n int
	if rows.Next() {
		_ = rows.Scan(&n)
	}
	return n
}

// TestVault_LiveRoundTrip proves the live container round-trips and is compressed
// on disk (far smaller than logical, and not a raw SQLite file).
func TestVault_LiveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db.vault")
	body := strings.Repeat("the quick brown fox jumps over the lazy dog ", 64)
	const n = 1000

	db, err := vault.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, db, body, n)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(string(raw), "SQLite format 3") {
		t.Fatal("on-disk file is a raw SQLite database, not a vault container")
	}
	logical := int64(len(body)) * n
	if int64(len(raw)) >= logical/2 {
		t.Fatalf("on-disk %d bytes is not << logical %d (not compressed)", len(raw), logical)
	}

	db2, err := vault.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if got := count(t, db2); got != n {
		t.Fatalf("count = %d, want %d", got, n)
	}
}

// TestVault_Encrypted proves a compressed+encrypted live container leaves no
// plaintext on disk, reopens with the key, and rejects a wrong key.
func TestVault_Encrypted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enc.db.vault")
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	const secret = "classified-payload-xyz"

	db, err := vault.OpenConfig(
		t.Context(),
		gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()},
		vault.Options{Level: vault.CompressionBest, Key: key},
	)
	if err != nil {
		t.Fatal(err)
	}
	write(t, db, strings.Repeat(secret, 32), 200)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("plaintext leaked into the encrypted vault on disk")
	}

	db2, err := vault.OpenConfig(
		t.Context(),
		gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()},
		vault.Options{Key: key},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if got := count(t, db2); got != 200 {
		t.Fatalf("count = %d, want 200", got)
	}

	wrong := make([]byte, 32)
	for i := range wrong {
		wrong[i] = 0xAA
	}
	if bad, err := vault.OpenConfig(t.Context(), gosqlite.Config{Path: path}, vault.Options{Key: wrong}); err == nil {
		if _, err := bad.QueryContext(context.Background(), `SELECT count(*) FROM t`); err == nil {
			t.Fatal("wrong key read the encrypted vault")
		}
		_ = bad.Close()
	}
}

// TestVault_Snapshot exercises the archival snapshot model round-trip.
func TestVault_Snapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snap.db.vault")
	db, err := vault.OpenSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, db, strings.Repeat("compress me ", 100), 500)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := vault.OpenSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if got := count(t, db2); got != 500 {
		t.Fatalf("snapshot count = %d, want 500", got)
	}
}

// TestVault_AuthenticateOnReopen: a container records that it is authenticated,
// so a reopen without Options.Authenticate still verifies it and still
// authenticates what it writes, and a damaged one is refused as tampered either
// way. Authenticate on reopen adds the requirement itself: it refuses a container
// that does not carry the mark.
func TestVault_AuthenticateOnReopen(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	open := func(path string, authenticate bool) (*liteorm.DB, error) {
		cfg := gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()}
		return vault.OpenConfig(t.Context(), cfg, vault.Options{Key: key, Authenticate: authenticate})
	}
	create := func(authenticate bool) string {
		path := filepath.Join(t.TempDir(), "auth.db.vault")
		db, err := open(path, authenticate)
		if err != nil {
			t.Fatal(err)
		}
		write(t, db, "hello", 30)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	path := create(true)
	for i, authenticate := range []bool{false, true} {
		db, err := open(path, authenticate)
		if err != nil {
			t.Fatalf("reopen with Authenticate %v: %v", authenticate, err)
		}
		if got := count(t, db); got != 30+i {
			t.Errorf("reopen with Authenticate %v: %d rows, want %d", authenticate, got, 30+i)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO t (body) VALUES ('more')`); err != nil {
			t.Errorf("write after a reopen with Authenticate %v: %v", authenticate, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Damage one byte in each part of the file past the header blocks: both
	// reopens find exactly the same damage.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// read opens data and reads every row, returning the first error.
	read := func(data []byte, authenticate bool) error {
		p := filepath.Join(t.TempDir(), "damaged.db.vault")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		db, err := open(p, authenticate)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		rows, err := db.QueryContext(t.Context(), `SELECT body FROM t`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
		}
		return rows.Err()
	}
	refused := 0
	for off := 2 * 4096; off < len(raw); off += 4096 {
		damaged := bytes.Clone(raw)
		damaged[off+100] ^= 0xff
		without, with := read(damaged, false), read(damaged, true)
		if (without == nil) != (with == nil) {
			t.Errorf("damage at %d: without Authenticate: %v, with it: %v", off+100, without, with)
		}
		for _, err := range []error{without, with} {
			if err != nil && !errors.Is(err, gvault.ErrTampered) {
				t.Errorf("damage at %d: %v, want ErrTampered", off+100, err)
			}
		}
		if with != nil {
			refused++
		}
	}
	if refused == 0 {
		t.Error("no damaged container was refused")
	}

	unmarked := create(false)
	if db, err := open(unmarked, true); !errors.Is(err, gvault.ErrNotAuthenticated) {
		if err == nil {
			_ = db.Close()
		}
		t.Errorf("reopen of a container without the mark, with Authenticate = %v, want ErrNotAuthenticated", err)
	}
}

// TestVault_ReadWriteTransactionTakesWriteLock: a read-write transaction on a
// vault database begins with the write lock, as on sqlite.Open, so a second
// one waits for the first; a read-only transaction does not wait.
func TestVault_ReadWriteTransactionTakesWriteLock(t *testing.T) {
	ctx := context.Background()
	for name, open := range map[string]func(string) (*liteorm.DB, error){
		"live":     func(p string) (*liteorm.DB, error) { return vault.Open(t.Context(), p) },
		"snapshot": func(p string) (*liteorm.DB, error) { return vault.OpenSnapshot(t.Context(), p) },
	} {
		t.Run(name, func(t *testing.T) {
			db, err := open(filepath.Join(t.TempDir(), "app.db.vault"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			write(t, db, "x", 1)
			w, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = w.Rollback(ctx) }()
			if _, err := w.ExecContext(ctx, `INSERT INTO t (body) VALUES ('y')`); err != nil {
				t.Fatal(err)
			}
			begin := func(opts liteorm.TxOptions) bool {
				bctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
				tx, err := db.BeginTx(bctx, opts)
				if err != nil {
					return false
				}
				_ = tx.Rollback(ctx)
				return true
			}
			if begin(liteorm.TxOptions{}) {
				t.Fatal("a read-write transaction began while another held the write lock")
			}
			if !begin(liteorm.TxOptions{ReadOnly: true}) {
				t.Fatal("a read-only transaction waited for the writer")
			}
		})
	}
}

// TestVault_RefusesItsOwnPragmasInExtra: a pragma the vault applies itself is
// refused in Pragmas.Extra, naming it, and the field for it is honoured.
func TestVault_RefusesItsOwnPragmasInExtra(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "app.db.vault")
	cfg := gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()}
	cfg.Pragmas.Extra = map[string]string{"busy_timeout": "10000"}
	db, err := vault.OpenConfig(ctx, cfg, vault.Options{})
	if err == nil {
		_ = db.Close()
		t.Fatal("Pragmas.Extra set busy_timeout")
	}
	if !strings.Contains(err.Error(), "busy_timeout") {
		t.Errorf("error %q does not name the pragma", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused open left a file: %v", err)
	}

	cfg.Pragmas.Extra = nil
	cfg.Pragmas.BusyTimeout = 10 * time.Second
	db, err = vault.OpenConfig(ctx, cfg, vault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ms int
	if err := db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&ms); err != nil || ms != 10000 {
		t.Errorf("busy_timeout = %d, %v; want 10000 from the field", ms, err)
	}
}
