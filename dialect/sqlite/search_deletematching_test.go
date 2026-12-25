package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	_ "gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// matchDoc has a string key and is deleted for good; its vectors are hook-synced.
type matchDoc struct {
	Code      string    `orm:"code,pk"`
	Kind      string    `orm:"kind"`
	Embedding []float32 `orm:"-"`
}

func (matchDoc) TableName() string { return "match_docs" }

func (matchDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 3)}
}

// matchNote keeps its text index in sync with triggers.
type matchNote struct {
	ID   int64
	Kind string `orm:"kind"`
	Body string `fts:""`
}

func (matchNote) TableName() string { return "match_notes" }

func openMatch(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "match.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestDeleteMatchingKeepsSidecars: rows deleted by condition leave the search sidecars
// of every kind as single deletes do.
func TestDeleteMatchingKeepsSidecars(t *testing.T) {
	ctx := context.Background()
	kind := query.Col[string]("kind")
	emb := []float32{0, 1, 0}
	entries := func(t *testing.T, db *liteorm.DB, table string) int64 {
		t.Helper()
		n, err := query.Raw[int64](ctx, db, "SELECT count(*) FROM "+table)
		if err != nil {
			t.Fatal(err)
		}
		return n[0]
	}

	t.Run("hooks, for good", func(t *testing.T) {
		db := openMatch(t)
		if err := orm.AutoMigrate[matchDoc](ctx, db); err != nil {
			t.Fatal(err)
		}
		docs := orm.NewRepo[matchDoc](db)
		seed := func(tx liteorm.Session) {
			t.Helper()
			for _, d := range []*matchDoc{{Code: "x", Kind: "a"}, {Code: "y", Kind: "a"}, {Code: "z", Kind: "b"}} {
				d.Embedding = emb
				if err := orm.NewRepo[matchDoc](tx).Create(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
		}
		seed(db)
		if n, err := docs.Filter(kind.Eq("a")).DeleteMatching(ctx); err != nil || n != 2 {
			t.Fatalf("%d rows, %v; want 2", n, err)
		}
		if n := entries(t, db, "match_docs_vec"); n != 1 {
			t.Errorf("%d vectors left, want 1", n)
		}
		hits, err := search.For[matchDoc](db).Vector(ctx, emb, 5)
		if err != nil || len(hits) != 1 || hits[0].Model.Code != "z" {
			t.Errorf("search finds %+v, %v; want z", hits, err)
		}

		// A sidecar that can't be written undoes the delete.
		execAllSQLite(t, db, "DROP TABLE match_docs_vec")
		if n, err := docs.Filter(kind.Eq("b")).DeleteMatching(ctx); err == nil || n != 0 {
			t.Errorf("without the sidecar: %d rows, %v; want an error", n, err)
		}
		if n, err := docs.Count(ctx); err != nil || n != 1 {
			t.Errorf("%d rows after the failure, %v; want 1", n, err)
		}
	})

	t.Run("hooks, soft", func(t *testing.T) {
		db := openMatch(t)
		if err := orm.AutoMigrate[atomicDoc](ctx, db); err != nil {
			t.Fatal(err)
		}
		docs := orm.NewRepo[atomicDoc](db)
		for _, slug := range []string{"a", "b"} {
			if err := docs.Create(ctx, &atomicDoc{Slug: slug, Embedding: emb}); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := docs.Where("slug = ?", "a").DeleteMatching(ctx); err != nil || n != 1 {
			t.Fatalf("%d rows, %v; want 1", n, err)
		}
		// The entry stays for Restore, and the searcher skips the row.
		if n := entries(t, db, "atomic_docs_vec"); n != 2 {
			t.Errorf("%d vectors, want 2", n)
		}
		hits, err := search.For[atomicDoc](db).Vector(ctx, emb, 5)
		if err != nil || len(hits) != 1 || hits[0].Model.Slug != "b" {
			t.Errorf("search finds %+v, %v; want b", hits, err)
		}
	})

	t.Run("triggers", func(t *testing.T) {
		db := openMatch(t)
		if err := orm.AutoMigrate[matchNote](ctx, db); err != nil {
			t.Fatal(err)
		}
		notes := orm.NewRepo[matchNote](db)
		for _, k := range []string{"a", "b"} {
			if err := notes.Create(ctx, &matchNote{Kind: k, Body: "gopher " + k}); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := notes.Filter(kind.Eq("a")).DeleteMatching(ctx); err != nil || n != 1 {
			t.Fatalf("%d rows, %v; want 1", n, err)
		}
		ids, err := query.Raw[string](ctx, db, "SELECT kind FROM match_notes WHERE id IN (SELECT rowid FROM match_notes_fts WHERE match_notes_fts MATCH 'gopher')")
		if err != nil || !slices.Equal(ids, []string{"b"}) {
			t.Errorf("full-text search finds %v, %v; want b", ids, err)
		}
	})
}

func execAllSQLite(t *testing.T, db *liteorm.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.ExecContext(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
}
