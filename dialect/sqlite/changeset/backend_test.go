package changeset_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

// TestChangeset_OtherDialectUnsupported: a database/sql-backed session on
// another dialect is refused with ErrUnsupportedBackend before anything reaches
// its driver connection, even when that connection could serve the changeset
// operations.
func TestChangeset_OtherDialectUnsupported(t *testing.T) {
	ctx := context.Background()
	for _, d := range []dialect.Dialect{sqlgen.MySQL, sqlgen.MSSQL, sqlgen.Postgres} {
		t.Run(d.Name(), func(t *testing.T) {
			sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "other.db"))
			if err != nil {
				t.Fatal(err)
			}
			db := sqladapter.Open(sdb, d, func(err error) error { return err })
			defer db.Close()

			ran := false
			_, err = changeset.Capture(ctx, db, nil, func(context.Context, liteorm.Session) error {
				ran = true
				return nil
			})
			if !errors.Is(err, sqlite.ErrUnsupportedBackend) {
				t.Errorf("Capture: err = %v, want ErrUnsupportedBackend", err)
			}
			if ran {
				t.Error("Capture ran its callback on an unsupported backend")
			}
			if err := changeset.Apply(ctx, db, []byte("x")); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
				t.Errorf("Apply: err = %v, want ErrUnsupportedBackend", err)
			}
			if _, err := changeset.Invert(ctx, db, []byte("x")); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
				t.Errorf("Invert: err = %v, want ErrUnsupportedBackend", err)
			}
			if _, err := changeset.Concat(ctx, db, []byte("x"), []byte("y")); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
				t.Errorf("Concat: err = %v, want ErrUnsupportedBackend", err)
			}
			if calls := srv.Calls(); len(calls) != 0 {
				t.Errorf("wire operations reached the driver: %v", calls)
			}
			if st := sdb.Stats(); st.OpenConnections != 0 {
				t.Errorf("a connection was opened: %d open", st.OpenConnections)
			}
		})
	}
}

// TestChangeset_RemoteUnsupported: a remote Apply refuses conflict handlers and
// table filters, which would run client-side, with sqlite.ErrUnsupportedBackend
// before anything reaches the server.
func TestChangeset_RemoteUnsupported(t *testing.T) {
	ctx := context.Background()
	sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqladapter.Open(sdb, sqlgen.SQLite, func(err error) error { return err })
	defer db.Close()

	err = changeset.Apply(ctx, db, []byte("x"), changeset.WithTableFilter(func(string) bool { return true }))
	if !errors.Is(err, sqlite.ErrUnsupportedBackend) {
		t.Errorf("remote Apply with a table filter: err = %v, want sqlite.ErrUnsupportedBackend", err)
	}
	if calls := srv.Calls(); len(calls) != 0 {
		t.Errorf("wire operations reached the driver: %v", calls)
	}
}

// TestChangeset_RemoteDriverWithoutChangesets: a remote driver that cannot run
// changesets over the wire is reported as unsupported by Apply, Invert and
// Concat, naming the missing driver support.
func TestChangeset_RemoteDriverWithoutChangesets(t *testing.T) {
	ctx := context.Background()
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqladapter.Open(sdb, sqlgen.SQLite, func(err error) error { return err })
	defer db.Close()
	for name, call := range map[string]func() error{
		"Apply":  func() error { return changeset.Apply(ctx, db, []byte("x")) },
		"Invert": func() error { _, err := changeset.Invert(ctx, db, []byte("x")); return err },
		"Concat": func() error { _, err := changeset.Concat(ctx, db, []byte("x"), []byte("y")); return err },
	} {
		err := call()
		if !errors.Is(err, sqlite.ErrUnsupportedBackend) || !strings.Contains(err.Error(), "does not support changesets over the wire") {
			t.Errorf("%s: err = %v, want ErrUnsupportedBackend naming the driver", name, err)
		}
	}
}

// TestCapture_RemoteEndsCaptureOrDiscardsConn: a remote capture is ended on the
// server even when the caller's context was cancelled, and a connection whose
// capture could not be ended is discarded, so no pooled connection is handed
// out with a capture still recording.
func TestCapture_RemoteEndsCaptureOrDiscardsConn(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) (*liteorm.DB, *remotefake.Server) {
		sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
		if err != nil {
			t.Fatal(err)
		}
		sdb.SetMaxOpenConns(1)
		db := sqlite.WrapDB(sdb)
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.ExecContext(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
			t.Fatal(err)
		}
		return db, srv
	}

	t.Run("cancelled context", func(t *testing.T) {
		db, srv := open(t)
		cctx, cancel := context.WithCancel(ctx)
		_, err := changeset.Capture(cctx, db, nil, func(ctx context.Context, s liteorm.Session) error {
			cancel()
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Capture err = %v, want context.Canceled", err)
		}
		if n := srv.Capturing(); n != 0 {
			t.Fatalf("%d connection(s) left capturing", n)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO users (name) VALUES ('next')`); err != nil {
			t.Fatalf("next statement on the pool: %v", err)
		}
	})

	t.Run("end capture fails", func(t *testing.T) {
		db, srv := open(t)
		srv.FailEndCapture()
		_, err := changeset.Capture(ctx, db, nil, func(ctx context.Context, s liteorm.Session) error {
			_, err := s.ExecContext(ctx, `INSERT INTO users (name) VALUES ('a')`)
			return err
		})
		if err == nil {
			t.Fatal("Capture succeeded although its capture could not be ended")
		}
		if n := srv.Capturing(); n != 0 {
			t.Fatalf("%d pooled connection(s) still capturing", n)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO users (name) VALUES ('next')`); err != nil {
			t.Fatalf("next statement on the pool: %v", err)
		}
	})
}
