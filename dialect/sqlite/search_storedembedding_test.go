package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	_ "gosqlite.org/vec"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// storedDoc's embedding is a column, and hooks keep its index.
type storedDoc struct {
	ID        int64        `orm:"id,pk,omitzero"`
	Slug      string       `orm:"slug,unique"`
	Title     string       `orm:"title"`
	Embedding []float32    `orm:"embedding,codec:json" vec:"dim=8;sync=hooks"`
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}

// TestStoredEmbeddingIndex: the hook-synced index of an embedding that is a column holds
// what the column does after every write: one that leaves the column out leaves the index
// alone, and one that stores NULL removes the entry.
func TestStoredEmbeddingIndex(t *testing.T) {
	ctx := context.Background()
	type repo = *orm.Repo[storedDoc]
	onSlug := query.OnConflict("slug")
	// Every case starts with the row 1, slug a, embedding 1.
	doc := func(vec int) *storedDoc {
		return &storedDoc{ID: 1, Slug: "a", Title: "new", Embedding: upVec(vec)}
	}
	for name, tc := range map[string]struct {
		write func(r repo) error
		want  map[int64]int // the embedding by key, 0 for none
	}{
		"Update":                      {func(r repo) error { return r.Update(ctx, doc(2)) }, map[int64]int{1: 2}},
		"Update to NULL":              {func(r repo) error { return r.Update(ctx, &storedDoc{ID: 1, Slug: "a"}) }, map[int64]int{1: 0}},
		"UpdateOnly of the title":     {func(r repo) error { return r.UpdateOnly(ctx, doc(2), "title") }, map[int64]int{1: 1}},
		"UpdateOnly without it":       {func(r repo) error { return r.UpdateOnly(ctx, &storedDoc{ID: 1, Title: "x"}, "title") }, map[int64]int{1: 1}},
		"UpdateOnly of the embedding": {func(r repo) error { return r.UpdateOnly(ctx, doc(2), "Embedding") }, map[int64]int{1: 2}},
		"Select":                      {func(r repo) error { return r.Only("title").Update(ctx, doc(2)) }, map[int64]int{1: 1}},
		"Omit":                        {func(r repo) error { return r.Omit("embedding").Update(ctx, doc(2)) }, map[int64]int{1: 1}},
		"Save":                        {func(r repo) error { return r.Save(ctx, doc(2)) }, map[int64]int{1: 2}},
		"Save without it":             {func(r repo) error { return r.Omit("Embedding").Save(ctx, doc(2)) }, map[int64]int{1: 1}},
		"Restore":                     {func(r repo) error { return r.Restore(ctx, doc(2)) }, map[int64]int{1: 1}},
		"Create without it":           {func(r repo) error { return r.Omit("Embedding").Create(ctx, &storedDoc{Slug: "b", Embedding: upVec(2)}) }, map[int64]int{1: 1, 2: 0}},
		"CreateMany": {func(r repo) error {
			return r.CreateMany(ctx, []*storedDoc{{Slug: "b", Embedding: upVec(2)}, {Slug: "c"}}, 0)
		}, map[int64]int{1: 1, 2: 2, 3: 0}},
		"CreateMany without": {func(r repo) error {
			return r.Omit("embedding").CreateMany(ctx, []*storedDoc{{Slug: "b", Embedding: upVec(2)}}, 0)
		}, map[int64]int{1: 1, 2: 0}},
		"Upsert":              {func(r repo) error { return r.Upsert(ctx, doc(2), onSlug) }, map[int64]int{1: 2}},
		"Upsert to NULL":      {func(r repo) error { return r.Upsert(ctx, &storedDoc{Slug: "a"}, onSlug) }, map[int64]int{1: 0}},
		"Upsert of the title": {func(r repo) error { return r.Upsert(ctx, doc(2), onSlug.DoUpdate("title")) }, map[int64]int{1: 1}},
		"Upsert that inserts": {func(r repo) error {
			return r.Upsert(ctx, &storedDoc{Slug: "b", Embedding: upVec(3)}, onSlug.DoUpdate("title"))
		}, map[int64]int{1: 1, 2: 3}},
		"Upsert with Set": {func(r repo) error { return r.Upsert(ctx, doc(2), onSlug.Set(query.Col[string]("title").To("x"))) }, map[int64]int{1: 1}},
		"UpsertMany of titles": {func(r repo) error {
			return r.UpsertMany(ctx, []*storedDoc{doc(2), {Slug: "b", Embedding: upVec(3)}, {Slug: "b", Embedding: upVec(4)}}, 0, onSlug.DoUpdate("title"))
		}, map[int64]int{1: 1, 2: 3}},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "stored.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := orm.AutoMigrate[storedDoc](ctx, db); err != nil {
				t.Fatal(err)
			}
			r := orm.NewRepo[storedDoc](db)
			if err := r.Create(ctx, doc(1)); err != nil {
				t.Fatal(err)
			}
			if err := tc.write(r); err != nil {
				t.Fatal(err)
			}
			rows, err := query.Select[storedDoc](db).All(ctx)
			if err != nil {
				t.Fatal(err)
			}
			entries, got := map[string]string{}, map[int64]int{}
			for _, row := range rows {
				got[row.ID] = 0
				if len(row.Embedding) > 0 {
					entries[fmt.Sprint(row.ID)] = fmt.Sprintf("%X", vblob(row.Embedding...))
					for n := range 5 {
						if slices.Equal(row.Embedding, upVec(n)) {
							got[row.ID] = n
						}
					}
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("the table holds the embeddings %v, want %v", got, tc.want)
			}
			if index := upEntries[storedDoc](t, db); !maps.Equal(index, entries) {
				t.Errorf("the index holds %v, the table %v", index, entries)
			}
		})
	}
}

// TestUpsertKeepsTheCallersEmbedding: what an upsert reads of the row for the index
// doesn't reach the model, nor the slice it shares with the caller.
func TestUpsertKeepsTheCallersEmbedding(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "stored.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[storedDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	r := orm.NewRepo[storedDoc](db)
	if err := r.Create(ctx, &storedDoc{Slug: "a", Embedding: upVec(1)}); err != nil {
		t.Fatal(err)
	}
	shared := upVec(2)
	v := &storedDoc{Slug: "a", Title: "new", Embedding: shared}
	if err := r.Upsert(ctx, v, query.OnConflict("slug").DoUpdate("title")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Embedding, upVec(2)) || !slices.Equal(shared, upVec(2)) {
		got, _ := json.Marshal([][]float32{v.Embedding, shared})
		t.Errorf("the model and the caller's slice hold %s, want what they held", got)
	}
}
