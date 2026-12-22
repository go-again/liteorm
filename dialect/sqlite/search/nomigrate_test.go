package search_test

import (
	"context"
	"path/filepath"
	"testing"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// nmNote indexes a column managed outside AutoMigrate.
type nmNote struct {
	ID    int64
	Title string
	Body  string `orm:"body,nomigrate"`
}

func (nmNote) TableName() string { return "nm_notes" }

func (nmNote) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title", "Body")}
}

// A full-text index over a nomigrate column works once the column exists:
// AutoMigrate provisions the sidecar and its triggers over the hand-made
// column.
func TestFullTextNoMigrateColumn(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "nm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TABLE nm_notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[nmNote](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[nmNote](db)
	for _, n := range []*nmNote{{Title: "one", Body: "alpha beta"}, {Title: "two", Body: "gamma"}} {
		if err := repo.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	hits, err := search.For[nmNote](db).FullText(ctx, search.Term("gamma"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Model.Title != "two" || hits[0].Model.Body != "gamma" {
		t.Fatalf("hits = %+v, want the note titled two", hits)
	}
}
