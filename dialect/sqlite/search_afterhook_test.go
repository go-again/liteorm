package sqlite_test

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"testing"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// afterEffect is what the After hooks of the models below do with the struct.
type afterEffect struct {
	Drop  bool // the embedding goes
	Rekey bool // the key changes
	Late  int  // the embedding is this one
	Again int  // the hook stores the row with this one itself
}

func (e afterEffect) run(id *int64, emb *[]float32, again func(id int64, emb []float32) error) error {
	key := *id
	if e.Drop {
		*emb = nil
	}
	if e.Rekey {
		*id += 100
	}
	if e.Late > 0 {
		*emb = upVec(e.Late)
	}
	if e.Again > 0 {
		return again(key, upVec(e.Again))
	}
	return nil
}

// afterColumn's embedding is a column.
type afterColumn struct {
	ID        int64       `orm:"id,pk,omitzero"`
	Slug      string      `orm:"slug,unique"`
	Embedding []float32   `orm:"embedding,codec:json" vec:"dim=8;sync=hooks"`
	Effect    afterEffect `orm:"-"`
}

func (v *afterColumn) AfterSave(ctx context.Context, ev *orm.Event[afterColumn]) error {
	return v.Effect.run(&v.ID, &v.Embedding, func(id int64, emb []float32) error {
		return orm.NewRepo[afterColumn](ev.Sess).Update(ctx, &afterColumn{ID: id, Slug: v.Slug, Embedding: emb})
	})
}

// afterOwn's embedding is in the index only.
type afterOwn struct {
	ID        int64       `orm:"id,pk,omitzero"`
	Slug      string      `orm:"slug,unique"`
	Title     string      `orm:"title"`
	Embedding []float32   `orm:"-" vec:"dim=8;sync=hooks"`
	Effect    afterEffect `orm:"-"`
}

func (v *afterOwn) AfterSave(ctx context.Context, ev *orm.Event[afterOwn]) error {
	return v.Effect.run(&v.ID, &v.Embedding, func(id int64, emb []float32) error {
		return orm.NewRepo[afterOwn](ev.Sess).Update(ctx, &afterOwn{ID: id, Slug: v.Slug, Embedding: emb})
	})
}

// TestIndexBeforeAfterHooks: the vector index holds what a write stored under the key of
// its row, whatever an After hook then does with the struct.
func TestIndexBeforeAfterHooks(t *testing.T) {
	// Each write gives the embedding 2 to the row 1, which had 1, or to a new row.
	type want struct{ column, own int }
	for name, tc := range map[string]struct {
		effect afterEffect
		want   want // the embedding indexed afterwards
	}{
		"nothing":        {afterEffect{}, want{2, 2}},
		"drop":           {afterEffect{Drop: true}, want{2, 2}},
		"rekey":          {afterEffect{Rekey: true}, want{2, 2}},
		"drop and rekey": {afterEffect{Drop: true, Rekey: true}, want{2, 2}},
		// Nothing but the struct says what the embedding of the index alone is.
		"another one":     {afterEffect{Late: 3}, want{2, 3}},
		"another, rekey":  {afterEffect{Late: 3, Rekey: true}, want{2, 3}},
		"stored again":    {afterEffect{Again: 4}, want{4, 4}},
		"again, and drop": {afterEffect{Again: 4, Drop: true}, want{4, 4}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("column", func(t *testing.T) {
				testIndexBeforeAfterHooks(t, func(id int64, slug string, vec int, effect afterEffect) *afterColumn {
					return &afterColumn{id, slug, upVec(vec), effect}
				}, tc.effect, tc.want.column)
			})
			t.Run("own", func(t *testing.T) {
				testIndexBeforeAfterHooks(t, func(id int64, slug string, vec int, effect afterEffect) *afterOwn {
					return &afterOwn{id, slug, "", upVec(vec), effect}
				}, tc.effect, tc.want.own)
			})
		})
	}
}

func testIndexBeforeAfterHooks[T any](t *testing.T, model func(id int64, slug string, vec int, effect afterEffect) *T, effect afterEffect, want int) {
	ctx := context.Background()
	type repo = *orm.Repo[T]
	onSlug := query.OnConflict("slug")
	inserted := map[string]string{"1": upHex(1), "2": upHex(want)}
	updated := map[string]string{"1": upHex(want)}
	row := func(id int64, slug string) *T { return model(id, slug, 2, effect) }
	for name, tc := range map[string]struct {
		write func(r repo) error
		want  map[string]string
	}{
		"Create":              {func(r repo) error { return r.Create(ctx, row(0, "b")) }, inserted},
		"CreateWithRelations": {func(r repo) error { return r.CreateWithRelations(ctx, row(0, "b")) }, inserted},
		"CreateInBatches":     {func(r repo) error { return r.CreateInBatches(ctx, []*T{row(0, "b")}, 0) }, inserted},
		"Update":              {func(r repo) error { return r.Update(ctx, row(1, "a")) }, updated},
		"Save":                {func(r repo) error { return r.Save(ctx, row(1, "a")) }, updated},
		"Upsert":              {func(r repo) error { return r.Upsert(ctx, row(0, "a"), onSlug) }, updated},
		"UpsertInBatches":     {func(r repo) error { return r.UpsertInBatches(ctx, []*T{row(0, "a")}, onSlug, 0) }, updated},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "after.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := orm.AutoMigrate[T](ctx, db); err != nil {
				t.Fatal(err)
			}
			r := orm.NewRepo[T](db)
			if err := r.Create(ctx, model(0, "a", 1, afterEffect{})); err != nil {
				t.Fatal(err)
			}
			if err := tc.write(r); err != nil {
				t.Fatal(err)
			}
			if got := upEntries[T](t, db); !maps.Equal(got, tc.want) {
				t.Errorf("the index holds %v, want %v", got, tc.want)
			}
		})
	}
}

func upHex(n int) string { return fmt.Sprintf("%X", vblob(upVec(n)...)) }
