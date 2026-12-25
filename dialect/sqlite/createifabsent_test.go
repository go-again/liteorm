package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	_ "gosqlite.org/vec"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

type absentDoc struct {
	ID        int64     `orm:"id,pk"`
	Slug      string    `orm:"slug,unique"`
	Embedding []float32 `orm:"-"`
}

func (absentDoc) TableName() string { return "absent_docs" }

func (absentDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 2).WithSync(orm.SyncHooks)}
}

// TestCreateIfAbsentAndTheSearchIndex: the vector of a row that is there already doesn't
// reach the search index, neither under its key nor under the one the skipped model has.
func TestCreateIfAbsentAndTheSearchIndex(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "absent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[absentDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	specs, err := orm.SearchSpecs[absentDoc]()
	if err != nil {
		t.Fatal(err)
	}
	entries := func() []int64 {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT rowid FROM "`+specs[0].Name+`" ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}
	repo := orm.NewRepo[absentDoc](db)
	first := absentDoc{Slug: "a", Embedding: []float32{1, 0}}
	if created, err := repo.CreateIfAbsent(ctx, &first, "slug"); err != nil || !created || !slices.Equal(entries(), []int64{first.ID}) {
		t.Fatalf("created %t, %v; index holds %v", created, err, entries())
	}
	second := absentDoc{ID: 9, Slug: "a", Embedding: []float32{0, 1}}
	if created, err := repo.CreateIfAbsent(ctx, &second, "slug"); err != nil || created || !slices.Equal(entries(), []int64{first.ID}) {
		t.Errorf("created %t, %v; index holds %v, want %d alone", created, err, entries(), first.ID)
	}
}
