package sqlite_test

import (
	"context"
	"errors"
	"testing"

	_ "gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// TestKeyedWritesOutsideViewKeepSidecars: a write by key whose row is outside the view
// changes no entry of a search sidecar, whatever keeps that in sync.
func TestKeyedWritesOutsideViewKeepSidecars(t *testing.T) {
	ctx := context.Background()
	near, far := []float32{0, 1, 0}, []float32{1, 0, 0}

	t.Run("hooks", func(t *testing.T) {
		db := openMatch(t)
		if err := orm.AutoMigrateAll(ctx, db, []any{matchDoc{}, atomicDoc{}}); err != nil {
			t.Fatal(err)
		}
		docs := orm.NewRepo[matchDoc](db)
		if err := docs.Create(ctx, &matchDoc{Code: "x", Kind: "a", Embedding: near}); err != nil {
			t.Fatal(err)
		}
		view := docs.Where("kind = ?", "b")
		for name, write := range map[string]func(context.Context, *matchDoc) error{
			"Update": view.Update, "Save": view.Save, "Delete": view.Delete, "ForceDelete": view.ForceDelete,
			"UpdateOnly":              func(ctx context.Context, v *matchDoc) error { return view.UpdateOnly(ctx, v, "kind") },
			"Update without a column": view.Omit("kind").Update,
		} {
			if err := write(ctx, &matchDoc{Code: "x", Kind: "b", Embedding: far}); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("%s: %v, want ErrNoRows", name, err)
			}
			hits, err := search.For[matchDoc](db).Vector(ctx, near, 5)
			if err != nil || len(hits) != 1 || hits[0].Model.Kind != "a" || hits[0].Score != 0 {
				t.Fatalf("after %s the search finds %+v, %v; want x as it was", name, hits, err)
			}
		}
		// The same write inside the view moves the entry.
		if err := docs.Where("kind = ?", "a").Update(ctx, &matchDoc{Code: "x", Kind: "b", Embedding: far}); err != nil {
			t.Fatal(err)
		}
		if hits, err := search.For[matchDoc](db).Vector(ctx, far, 5); err != nil || len(hits) != 1 || hits[0].Score != 0 {
			t.Errorf("after an update the search finds %+v, %v; want x at its new place", hits, err)
		}

		soft := orm.NewRepo[atomicDoc](db)
		d := atomicDoc{Slug: "a", Embedding: near}
		if err := soft.Create(ctx, &d); err != nil {
			t.Fatal(err)
		}
		if err := soft.Delete(ctx, &d); err != nil {
			t.Fatal(err)
		}
		d.Embedding = far
		if err := soft.Where("slug = ?", "b").Restore(ctx, &d); !errors.Is(err, liteorm.ErrNoRows) || !d.DeletedAt.Valid {
			t.Errorf("Restore: %v with deletion time %v, want ErrNoRows and the time kept", err, d.DeletedAt)
		}
		if err := soft.Where("slug = ?", "a").Restore(ctx, &d); err != nil || d.DeletedAt.Valid {
			t.Errorf("Restore: %v with deletion time %v", err, d.DeletedAt)
		}
	})

	t.Run("triggers", func(t *testing.T) {
		db := openMatch(t)
		if err := orm.AutoMigrate[matchNote](ctx, db); err != nil {
			t.Fatal(err)
		}
		notes := orm.NewRepo[matchNote](db)
		n := matchNote{Kind: "a", Body: "gopher"}
		if err := notes.Create(ctx, &n); err != nil {
			t.Fatal(err)
		}
		view := notes.Filter(query.Col[string]("kind").Eq("b"))
		n.Body = "badger"
		for name, write := range map[string]func(context.Context, *matchNote) error{"Update": view.Update, "Save": view.Save, "Delete": view.Delete} {
			if err := write(ctx, &n); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("%s: %v, want ErrNoRows", name, err)
			}
		}
		found, err := query.Raw[string](ctx, db, "SELECT kind FROM match_notes WHERE id IN (SELECT rowid FROM match_notes_fts WHERE match_notes_fts MATCH 'gopher')")
		if err != nil || len(found) != 1 {
			t.Errorf("full-text search finds %v, %v; want the row", found, err)
		}
	})
}
