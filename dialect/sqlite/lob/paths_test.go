package lob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// TestRemote_WholeObjectLifecycle: over a remote session AutoMigrate provisions
// the store with the field's options, and WriteFrom, Size, ReadAll and Drop move
// whole objects through the server, persisting the id on the row.
func TestRemote_WholeObjectLifecycle(t *testing.T) {
	ctx := context.Background()
	db, srv := openRemote(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db, orm.WithLOBCompression("Content", orm.CompressionBetter), orm.WithLOBChunkSize("Content", 8192)); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	if !slices.Contains(srv.Calls(), `BlobProvision(ovdocs_content,8192,"better",false)`) {
		t.Fatalf("provision calls = %v", srv.Calls())
	}
	repo := orm.NewRepo[ovdoc](db)
	d := &ovdoc{}
	if err := repo.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	content := []byte("whole object")
	if n, err := lob.WriteFrom(ctx, db, d, "Content", bytes.NewReader(content)); err != nil || n != int64(len(content)) {
		t.Fatalf("WriteFrom = %d, %v", n, err)
	}
	stored, err := repo.Get(ctx, d.ID)
	if err != nil || stored.Content != d.Content || !d.Content.Allocated() {
		t.Fatalf("row id = %v (%v), struct id = %v", stored.Content, err, d.Content)
	}
	if n, err := lob.Size(ctx, db, d, "Content"); err != nil || n != int64(len(content)) {
		t.Fatalf("Size = %d, %v", n, err)
	}
	if got, err := lob.ReadAll(ctx, db, &stored, "Content"); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("ReadAll = %q, %v", got, err)
	}
	if err := lob.Drop(ctx, db, d, "Content"); err != nil {
		t.Fatalf("Drop: %v", err)
	}
	if d.Content.Allocated() || srv.Blobs("ovdocs_content") != 0 {
		t.Fatalf("after Drop: field %v, %d objects", d.Content, srv.Blobs("ovdocs_content"))
	}
	if stored, _ := repo.Get(ctx, d.ID); stored.Content.Allocated() {
		t.Fatal("Drop left the id on the row")
	}
	if n, err := lob.Size(ctx, db, d, "Content"); err != nil || n != 0 {
		t.Fatalf("Size after Drop = %d, %v", n, err)
	}
	if err := lob.Drop(ctx, db, d, "Content"); err != nil {
		t.Fatalf("Drop of an unallocated field: %v", err)
	}
}

// failingReader yields some bytes, then fails.
type failingReader struct{ sent bool }

var errReader = errors.New("reader failed")

func (r *failingReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, errReader
	}
	r.sent = true
	return copy(p, "partial"), nil
}

// TestWriteFrom_FailedFirstWriteLeavesNoObject: a WriteFrom whose reader fails
// on the field's first write leaves the field unallocated, on the struct and the
// row, and no object in the store, on a local and on a remote session. A failed
// write to an already-allocated field keeps its object.
func TestWriteFrom_FailedFirstWriteLeavesNoObject(t *testing.T) {
	ctx := context.Background()
	remote, srv := openRemote(t)
	for name, c := range map[string]struct {
		open    func() liteorm.Session
		objects func(liteorm.Session) int
	}{
		"local": {
			open: func() liteorm.Session { return openDB(t) },
			objects: func(db liteorm.Session) int {
				objs, err := lob.List[ovdoc](ctx, db, "Content")
				if err != nil {
					t.Fatal(err)
				}
				return len(objs)
			},
		},
		"remote": {
			open:    func() liteorm.Session { return remote },
			objects: func(liteorm.Session) int { return srv.Blobs("ovdocs_content") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := c.open()
			if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
				t.Fatalf("automigrate: %v", err)
			}
			repo := orm.NewRepo[ovdoc](db)
			d := &ovdoc{}
			if err := repo.Create(ctx, d); err != nil {
				t.Fatal(err)
			}
			if _, err := lob.WriteFrom(ctx, db, d, "Content", &failingReader{}); !errors.Is(err, errReader) {
				t.Fatalf("WriteFrom err = %v, want the reader's error", err)
			}
			if d.Content.Allocated() || c.objects(db) != 0 {
				t.Fatalf("failed first write: field %v, %d objects; want unallocated, none", d.Content, c.objects(db))
			}
			if stored, _ := repo.Get(ctx, d.ID); stored.Content.Allocated() {
				t.Fatal("failed first write left an id on the row")
			}

			if _, err := lob.WriteFrom(ctx, db, d, "Content", strings.NewReader("kept")); err != nil {
				t.Fatal(err)
			}
			id := d.Content
			if _, err := lob.WriteFrom(ctx, db, d, "Content", &failingReader{}); !errors.Is(err, errReader) {
				t.Fatalf("second WriteFrom err = %v, want the reader's error", err)
			}
			if d.Content != id || c.objects(db) != 1 {
				t.Fatalf("failed later write: field %v (was %v), %d objects; want the object kept", d.Content, id, c.objects(db))
			}
			if got, err := lob.ReadAll(ctx, db, d, "Content"); err != nil || !bytes.Equal(got, []byte("kept")) {
				t.Fatalf("ReadAll after a failed later write = %q, %v", got, err)
			}
		})
	}
}

var _ io.Reader = (*failingReader)(nil)
