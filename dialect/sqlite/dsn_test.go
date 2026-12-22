package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestOpen_LocalPathWithSchemeSeparator: a path is local even when it contains
// "://", unless what precedes it is a URL scheme. "a://b.db" names b.db in the
// directory "a:".
func TestOpen_LocalPathWithSchemeSeparator(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Chdir(dir)
	for _, d := range []string{"data/a:", "x y:", "1a:"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Skipf("this file system has no directory %q: %v", d, err)
		}
	}
	abs := filepath.Join(dir, "data")
	encrypted := func(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
		return sqlite.OpenEncrypted(ctx, path, make([]byte, 32), opts...)
	}
	config := func(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
		return sqlite.OpenConfig(ctx, gosqlite.Config{Path: path}, opts...)
	}
	for _, c := range []struct {
		open func(context.Context, string, ...liteorm.Option) (*liteorm.DB, error)
		dsn  string
		file string
	}{
		{sqlite.Open, "./data/a://b.db", "data/a:/b.db"},
		{sqlite.Open, "data/a:////slashes.db", "data/a:/slashes.db"},
		{sqlite.Open, abs + "/a://abs.db", "data/a:/abs.db"},
		{sqlite.Open, "x y://space.db", "x y:/space.db"},
		{sqlite.Open, "1a://digit.db", "1a:/digit.db"},
		{sqlite.Open, "file:data/a://uri.db", "data/a:/uri.db"},
		{sqlite.Open, "FILE:data/upper.db", "data/upper.db"},
		{sqlite.Open, "File://" + abs + "/authority.db", "data/authority.db"},
		{config, "data/a://config.db", "data/a:/config.db"},
		{encrypted, "data/a://encrypted.db", "data/a:/encrypted.db"},
	} {
		db, err := c.open(ctx, c.dsn)
		if err != nil {
			t.Errorf("%s: %v", c.dsn, err)
			continue
		}
		if _, ok := sqlite.Native(db); !ok {
			t.Errorf("%s opened a remote session", c.dsn)
		}
		if _, err := db.ExecContext(ctx, "CREATE TABLE t (x INTEGER)"); err != nil {
			t.Errorf("%s: %v", c.dsn, err)
		}
		if err := db.Close(); err != nil {
			t.Errorf("%s: close: %v", c.dsn, err)
		}
		if _, err := os.Stat(c.file); err != nil {
			t.Errorf("%s: %v", c.dsn, err)
		}
	}
}

// TestOpen_RemoteScheme: a DSN that starts with a URL scheme opens the remote
// driver registered for it, whatever the scheme's case; a scheme nobody
// registered is an error that names it, and creates no file.
func TestOpen_RemoteScheme(t *testing.T) {
	registerTestSchemes(t)
	db, err := sqlite.Open(t.Context(), "LiteormTest-Up://localhost:7777/app?x=a://b")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sqlite.Native(db); ok {
		t.Error("a registered scheme opened a local session")
	}
	_ = db.Close()

	dir := t.TempDir()
	t.Chdir(dir)
	if db, err := sqlite.Open(t.Context(), "liteormtest-unknown://localhost/app"); err == nil {
		_ = db.Close()
		t.Error("an unregistered scheme opened")
	} else if !strings.Contains(err.Error(), "liteormtest-unknown") {
		t.Errorf("err = %v, want it to name the scheme", err)
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("an unregistered scheme created %v", files)
	}
}
