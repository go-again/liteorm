package lob_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

func openRemote(t *testing.T) (*liteorm.DB, *remotefake.Server) {
	t.Helper()
	sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.WrapDB(sdb)
	t.Cleanup(func() { _ = db.Close() })
	return db, srv
}

// TestRemote_WriteFromRejectsOptions: over a remote session the store is
// provisioned with the field's tag options and objects take those; a per-call
// option cannot be honored there, so WriteFrom reports it as unsupported, naming
// the option, before allocating anything. Without options the write succeeds.
func TestRemote_WriteFromRejectsOptions(t *testing.T) {
	ctx := context.Background()
	db, srv := openRemote(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	d := &ovdoc{}
	if err := orm.NewRepo[ovdoc](db).Create(ctx, d); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name string
		opt  lob.ObjectOption
	}{
		{"WithCompression", lob.WithCompression(orm.CompressionBest)},
		{"WithRetention", lob.WithRetention(lob.RetentionPolicy{KeepVersions: 2})},
	} {
		_, err := lob.WriteFrom(ctx, db, d, "Content", strings.NewReader("x"), c.opt)
		if !errors.Is(err, sqlite.ErrUnsupportedSession) || !strings.Contains(err.Error(), c.name) {
			t.Fatalf("%s: err = %v, want ErrUnsupportedSession naming the option", c.name, err)
		}
	}
	if d.Content.Allocated() || srv.Blobs("ovdocs_content") != 0 {
		t.Fatal("a rejected WriteFrom allocated an object")
	}

	content := []byte("remote content")
	n, err := lob.WriteFrom(ctx, db, d, "Content", bytes.NewReader(content))
	if err != nil || n != int64(len(content)) {
		t.Fatalf("WriteFrom without options: n=%d err=%v", n, err)
	}
	got, err := lob.ReadAll(ctx, db, d, "Content")
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("ReadAll = %q, %v", got, err)
	}
}

// TestRemote_OtherDialectUnsupported: a database/sql-backed session on another
// dialect is not a remote SQLite session, even if its driver connection could
// serve the blob operations; every helper refuses it without touching the server.
func TestRemote_OtherDialectUnsupported(t *testing.T) {
	ctx := context.Background()
	sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "other.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqladapter.Open(sdb, sqlgen.MySQL, func(err error) error { return err })
	defer db.Close()
	d := &ovdoc{ID: 1}
	if _, err := lob.WriteFrom(ctx, db, d, "Content", strings.NewReader("x")); !errors.Is(err, sqlite.ErrUnsupportedSession) {
		t.Errorf("WriteFrom: err = %v, want ErrUnsupportedSession", err)
	}
	d.Content = orm.LOB(7)
	if _, err := lob.ReadAll(ctx, db, d, "Content"); !errors.Is(err, sqlite.ErrUnsupportedSession) {
		t.Errorf("ReadAll: err = %v, want ErrUnsupportedSession", err)
	}
	if _, err := lob.Size(ctx, db, d, "Content"); !errors.Is(err, sqlite.ErrUnsupportedSession) {
		t.Errorf("Size: err = %v, want ErrUnsupportedSession", err)
	}
	if err := lob.Drop(ctx, db, d, "Content"); !errors.Is(err, sqlite.ErrUnsupportedSession) {
		t.Errorf("Drop: err = %v, want ErrUnsupportedSession", err)
	}
	if calls := srv.Calls(); len(calls) != 0 {
		t.Errorf("wire operations reached the server: %v", calls)
	}
}
