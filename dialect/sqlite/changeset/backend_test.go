package changeset_test

import (
	"context"
	"errors"
	"path/filepath"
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
