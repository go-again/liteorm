package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestRemote_ConnStateRefused: a remote session has no connection of the server to
// itself, so a statement of its own that turns foreign keys off, which would miss the table
// rebuild after it, or that begins a transaction, which would take in the writes of other
// clients, is an error. Either sent as one text with what belongs to it works, and so does
// everything on a pool of a local driver.
func TestRemote_ConnStateRefused(t *testing.T) {
	ctx := context.Background()
	db := openRemoteFake(t)
	both := func(name string, check func(t *testing.T, sess liteorm.Session)) {
		t.Run(name, func(t *testing.T) {
			check(t, db)
			if err := db.RunPinned(ctx, func(p *liteorm.DB) error { check(t, p); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
	both("refused", func(t *testing.T, sess liteorm.Session) {
		for _, q := range []string{
			"PRAGMA foreign_keys=OFF", "pragma foreign_keys = 0;", " \n-- rebuild\nPRAGMA main.foreign_keys(false) ; -- off", "/* a */ PRAGMA \"foreign_keys\" = 'no'",
			"BEGIN", "begin immediate transaction;", "/* own */ BEGIN EXCLUSIVE -- now", "SAVEPOINT sp", "BEGIN DEFERRED",
		} {
			if _, err := sess.ExecContext(ctx, q); !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("Exec %q: %v, want ErrUnsupported", q, err)
			}
			if rows, err := sess.QueryContext(ctx, q); !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("Query %q: %v, want ErrUnsupported", q, err)
				if err == nil {
					_ = rows.Close()
				}
			}
		}
	})
	both("allowed", func(t *testing.T, sess liteorm.Session) {
		for _, q := range []string{
			"PRAGMA foreign_keys=ON", "PRAGMA foreign_keys", "PRAGMA foreign_key_check", "PRAGMA user_version=0",
			"PRAGMA foreign_keys=OFF; CREATE TABLE IF NOT EXISTS other (id INTEGER); PRAGMA foreign_keys=ON",
			"BEGIN; CREATE TABLE IF NOT EXISTS other (id INTEGER); COMMIT", "SELECT 'BEGIN'",
			"SELECT 'PRAGMA foreign_keys=OFF'",
		} {
			if _, err := sess.ExecContext(ctx, q); err != nil {
				t.Errorf("%q: %v", q, err)
			}
		}
	})

	local, err := sql.Open(gosqlite.DriverName, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	wrapped := sqlite.WrapDB(local)
	defer func() { _ = wrapped.Close() }()
	if err := wrapped.RunPinned(ctx, func(p *liteorm.DB) error {
		_, err := p.ExecContext(ctx, "PRAGMA foreign_keys=OFF")
		return err
	}); err != nil {
		t.Errorf("on a local pool: %v", err)
	}
}
