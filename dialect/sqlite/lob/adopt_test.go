package lob_test

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// renamedDoc is doc under a new table name, declaring the old one.
type renamedDoc struct {
	ID      int64 `orm:"id,pk"`
	Name    string
	Content orm.LOB `lob:"chunk=16"`
}

func (renamedDoc) TableName() string            { return "documents" }
func (renamedDoc) PreviousTableNames() []string { return []string{"docs"} }

// TestLOB_AdoptPreviousTableRefused proves that adopting a previous table for a
// model with a LOB field fails before touching anything: the content store is
// named after the table, so a rename would orphan it. The old table, its store
// and its content stay exactly as they were.
func TestLOB_AdoptPreviousTableRefused(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[doc](ctx, db); err != nil {
		t.Fatal(err)
	}
	d := &doc{Name: "a"}
	if err := orm.NewRepo[doc](db).Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	w, err := lob.Open(ctx, db, d, "Content")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("payload"), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}

	err = orm.AutoMigrate[renamedDoc](ctx, db)
	if err == nil || !strings.Contains(err.Error(), "LOB") || !strings.Contains(err.Error(), `"docs"`) {
		t.Fatalf("err = %v, want a LOB refusal naming the previous table", err)
	}
	if err := orm.AutoMigrateAll(ctx, db, renamedDoc{}); err == nil {
		t.Fatal("AutoMigrateAll: want the same LOB refusal")
	}

	after, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) {
		t.Fatalf("tables changed by a refused adoption:\nbefore %v\nafter  %v", before, after)
	}
	r, err := lob.Read(ctx, db, d, "Content")
	if err != nil {
		t.Fatal(err)
	}
	buf, err := io.ReadAll(io.NewSectionReader(r, 0, 7))
	if err != nil || string(buf) != "payload" {
		t.Fatalf("content after refused adoption = %q, %v", buf, err)
	}
}
