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
// option cannot be honoured there, so WriteFrom reports it as unsupported, naming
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
		opt  lob.Option
	}{
		{"WithCompression", lob.WithCompression(orm.CompressionBest)},
		{"WithVersioning", lob.WithVersioning(lob.Policy{KeepVersions: 2})},
	} {
		_, err := lob.WriteFrom(ctx, db, d, "Content", strings.NewReader("x"), c.opt)
		if !errors.Is(err, lob.ErrUnsupportedBackend) || !strings.Contains(err.Error(), c.name) {
			t.Fatalf("%s: err = %v, want ErrUnsupportedBackend naming the option", c.name, err)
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
