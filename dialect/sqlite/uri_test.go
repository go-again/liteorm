package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// pragmaText returns the value of PRAGMA name on one of db's connections.
func pragmaText(t *testing.T, db *liteorm.DB, name string) string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "PRAGMA "+name)
	if err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("PRAGMA %s: no row", name)
	}
	var v string
	if err := rows.Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// openURI opens dsn and closes it when the test ends.
func openURI(t *testing.T, dsn string) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("Open(%q): %v", dsn, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestOpenURI_PathAndParameters: a file: URI opens the file its path names, and
// its query parameters configure the connection instead of becoming part of the
// file name.
func TestOpenURI_PathAndParameters(t *testing.T) {
	t.Chdir(t.TempDir()) // a misread URI would create its file here
	dir := t.TempDir()
	path := filepath.Join(dir, "app db.db")
	db := openURI(t, "file:"+strings.ReplaceAll(path, " ", "%20")+"?_pragma=busy_timeout(1234)&_txlock=deferred")
	if _, err := db.ExecContext(context.Background(), "CREATE TABLE t (n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the URI's file was not created: %v", err)
	}
	if got := pragmaText(t, db, "busy_timeout"); got != "1234" {
		t.Errorf("busy_timeout = %s, want 1234 from the URI", got)
	}
	if got := pragmaText(t, db, "journal_mode"); got != "wal" {
		t.Errorf("journal_mode = %s, want the preset's wal", got)
	}
	if got := pragmaText(t, db, "foreign_keys"); got != "1" {
		t.Errorf("foreign_keys = %s, want the preset's 1", got)
	}
	for _, e := range mustReadDir(t, ".") {
		t.Errorf("Open created %q in the working directory", e)
	}
}

func mustReadDir(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// TestOpenURI_OverridesPreset: a pragma the URI sets, in either spelling the
// driver accepts, replaces the preset's value for that pragma.
func TestOpenURI_OverridesPreset(t *testing.T) {
	dir := t.TempDir()
	db := openURI(t, "file:"+filepath.Join(dir, "a.db")+"?_pragma=journal_mode(DELETE)&_foreign_keys=off&_timeout=250")
	if got := pragmaText(t, db, "journal_mode"); got != "delete" {
		t.Errorf("journal_mode = %s, want delete from the URI", got)
	}
	if got := pragmaText(t, db, "foreign_keys"); got != "0" {
		t.Errorf("foreign_keys = %s, want 0 from the URI", got)
	}
	if got := pragmaText(t, db, "busy_timeout"); got != "250" {
		t.Errorf("busy_timeout = %s, want 250 from the URI", got)
	}
}

// TestOpenURI_ReadOnlyMode: mode=ro opens an existing file read-only, so a write
// is refused, and refuses a file that does not exist.
func TestOpenURI_ReadOnlyMode(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.db")
	rw := openURI(t, path)
	if _, err := rw.ExecContext(ctx, "CREATE TABLE t (n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	_ = rw.Close()

	ro := openURI(t, "file:"+path+"?mode=ro")
	_, err := ro.ExecContext(ctx, "INSERT INTO t (n) VALUES (1)")
	if !errors.Is(err, liteorm.ErrReadOnly) {
		t.Errorf("write on mode=ro: %v, want ErrReadOnly", err)
	}
	if db, err := sqlite.Open(t.Context(), "file:"+filepath.Join(t.TempDir(), "missing.db")+"?mode=ro"); err == nil {
		_ = db.Close()
		t.Error("mode=ro opened a file that does not exist")
	}
}

// TestOpenURI_UnknownParameter: a parameter the driver does not understand is an
// error from Open, not silently dropped.
func TestOpenURI_UnknownParameter(t *testing.T) {
	t.Chdir(t.TempDir())
	dsn := "file:" + filepath.Join(t.TempDir(), "a.db") + "?_busy_timout=100"
	db, err := sqlite.Open(t.Context(), dsn)
	if err == nil {
		_ = db.Close()
		t.Fatalf("Open(%q) accepted a misspelled parameter", dsn)
	}
	if !strings.Contains(err.Error(), "_busy_timout") {
		t.Errorf("error %q does not name the parameter", err)
	}
}

// TestOpenURI_TimeFormat: a connection setting carried only by the URI, such
// as the time layout the driver writes, reaches the driver.
func TestOpenURI_TimeFormat(t *testing.T) {
	ctx := context.Background()
	db := openURI(t, "file:"+filepath.Join(t.TempDir(), "a.db")+"?_time_format=datetime")
	if _, err := db.ExecContext(ctx, "CREATE TABLE t (at TEXT)"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if _, err := db.ExecContext(ctx, "INSERT INTO t (at) VALUES (?)", at); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT at FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got string
	if !rows.Next() {
		t.Fatal("no row")
	}
	if err := rows.Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "2026-03-04 05:06:07" {
		t.Errorf("stored %q, want the datetime layout", got)
	}
}

// TestOpenURI_Memory: an in-memory URI without a shared cache opens one
// database for the whole handle, shared by its pooled connections and private
// to it; with cache=shared it is the process-wide named database.
func TestOpenURI_Memory(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	for _, dsn := range []string{"file::memory:?_txlock=deferred", "file:scratch?mode=memory"} {
		t.Run(dsn, func(t *testing.T) {
			db := openURI(t, dsn)
			if _, err := db.ExecContext(ctx, "CREATE TABLE t (n INTEGER)"); err != nil {
				t.Fatal(err)
			}
			// A table created on one connection is visible on another.
			if err := db.RunPinned(ctx, func(pinned *liteorm.DB) error {
				tx, err := db.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if n := countRows(t, ctx, pinned, "t"); n != 0 {
					t.Errorf("count = %d", n)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			other := openURI(t, dsn)
			if _, err := other.ExecContext(ctx, "SELECT count(*) FROM t"); err == nil {
				t.Error("a second handle sees the first handle's in-memory database")
			}
		})
	}
	t.Run("cache=shared", func(t *testing.T) {
		dsn := "file:uri_shared?mode=memory&cache=shared"
		a := openURI(t, dsn)
		if _, err := a.ExecContext(ctx, "CREATE TABLE t (n INTEGER)"); err != nil {
			t.Fatal(err)
		}
		b := openURI(t, dsn)
		if n := countRows(t, ctx, b, "t"); n != 0 {
			t.Fatalf("count = %d", n)
		}
	})
	for _, e := range mustReadDir(t, ".") {
		t.Errorf("Open created %q in the working directory", e)
	}
}
