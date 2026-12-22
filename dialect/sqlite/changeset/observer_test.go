package changeset_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/dialect/sqlite/internal/remotefake"
)

type sqlRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *sqlRecorder) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (r *sqlRecorder) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	r.mu.Lock()
	r.sql = append(r.sql, ev.SQL)
	r.mu.Unlock()
}

func (r *sqlRecorder) saw(sql string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.sql, sql)
}

// TestCapture_InheritsObservers: statements fn runs on the capture handle reach
// the observers registered on the source DB, on a local and on a remote session.
func TestCapture_InheritsObservers(t *testing.T) {
	ctx := context.Background()
	const insert = `INSERT INTO users (name) VALUES ('observed')`
	run := func(t *testing.T, db *liteorm.DB, rec *sqlRecorder) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if _, err := changeset.Capture(ctx, db, nil, func(ctx context.Context, s liteorm.Session) error {
			_, err := s.ExecContext(ctx, insert)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !rec.saw(insert) {
			t.Fatal("observer did not see a statement run on the capture handle")
		}
	}
	t.Run("local", func(t *testing.T) {
		rec := &sqlRecorder{}
		db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "obs.db"), liteorm.WithObserver(rec))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		run(t, db, rec)
	})
	t.Run("remote", func(t *testing.T) {
		rec := &sqlRecorder{}
		sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "obs.db"))
		if err != nil {
			t.Fatal(err)
		}
		db := sqlite.WrapDB(sdb, liteorm.WithObserver(rec))
		defer db.Close()
		run(t, db, rec)
	})
}
