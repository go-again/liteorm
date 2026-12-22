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
	w, err := lob.OpenWriter(ctx, db, d, "Content")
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
	if err := orm.AutoMigrateAll(ctx, db, []any{renamedDoc{}}); err == nil {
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

// plainNote is a table from before its model gained a LOB field.
type plainNote struct {
	ID   int64 `orm:"id,pk"`
	Name string
}

func (plainNote) TableName() string { return "notes_v1" }

// lobNote is plainNote under a new table name, with a LOB field.
type lobNote struct {
	ID      int64 `orm:"id,pk"`
	Name    string
	Content orm.LOB `lob:"chunk=16"`
}

func (lobNote) TableName() string            { return "notes" }
func (lobNote) PreviousTableNames() []string { return []string{"notes_v1"} }

// TestLOB_AdoptPreviousTableWithoutStore: a LOB field blocks adoption only when a
// content store named after the previous or the current table exists. Without
// one the rename orphans nothing: the table is adopted and its store provisioned
// under the new name.
func TestLOB_AdoptPreviousTableWithoutStore(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[plainNote](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[plainNote](db).Create(ctx, &plainNote{Name: "kept"}); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[lobNote](ctx, db); err != nil {
		t.Fatalf("adopt without a store: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM notes`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"kept"}) {
		t.Fatalf("adopted rows = %v, want [kept]", names)
	}
	tables, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(tables, "notes_v1") || !slices.Contains(tables, "notes_content_objects") {
		t.Fatalf("tables = %v, want notes_v1 adopted and the store under the new name", tables)
	}
}

// TestLOB_AdoptIgnoresUnrelatedPrefixedTable: only the store's own tables block an
// adoption, not a table whose name merely starts with the store name.
func TestLOB_AdoptIgnoresUnrelatedPrefixedTable(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[plainNote](ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE notes_v1_content_archive (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[lobNote](ctx, db); err != nil {
		t.Fatalf("an unrelated table blocked the adoption: %v", err)
	}
}

// TestLOB_AdoptRefusalNamesEveryStoreTable: the refusal lists exactly the tables a
// provisioned store has, so the names adoption checks follow the store's layout.
func TestLOB_AdoptRefusalNamesEveryStoreTable(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[doc](ctx, db); err != nil {
		t.Fatal(err)
	}
	tables, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var store []string
	for _, n := range tables {
		if strings.HasPrefix(n, orm.LOBStoreName("docs", "content")+"_") {
			store = append(store, n)
		}
	}
	if len(store) == 0 {
		t.Fatal("no store tables provisioned")
	}
	err = orm.AutoMigrate[renamedDoc](ctx, db)
	if err == nil {
		t.Fatal("want a refusal while the store exists")
	}
	if want := "(" + strings.Join(store, ", ") + ")"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to list the store tables %s", err, want)
	}
}
