package lob_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// nmDoc's LOB column is managed outside AutoMigrate.
type nmDoc struct {
	ID      int64 `orm:"id,pk"`
	Name    string
	Content orm.LOB `orm:"content,nomigrate" lob:"chunk=16"`
}

func (nmDoc) TableName() string { return "nm_docs" }

// A nomigrate LOB field works over a column created by hand: AutoMigrate
// provisions its store and leaves the column alone.
func TestLOBNoMigrateColumn(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE nm_docs (id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT '', content INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[nmDoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[nmDoc](db)
	d := &nmDoc{Name: "a"}
	if err := repo.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("abcd"), 10)
	w, err := lob.OpenWriter(ctx, db, d, "Content")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := w.WriteAt(want, 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = w.Close()
	got, err := repo.Get(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Content.Allocated() || got.Content.ID() != d.Content.ID() {
		t.Fatalf("reloaded Content = %d, want %d", got.Content.ID(), d.Content.ID())
	}
	r, err := lob.Read(ctx, db, &got, "Content")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	all, err := io.ReadAll(io.NewSectionReader(r, 0, int64(len(want))))
	_ = r.Close()
	if err != nil || !bytes.Equal(all, want) {
		t.Fatalf("read %q (%v), want %q", all, err, want)
	}
}
