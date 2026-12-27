package search_test

import (
	"context"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// hitSummary is a search result reduced to comparable values.
type hitSummary struct {
	ID    int64
	Score float64
}

func summarize(hits []search.Hit[article]) []hitSummary {
	out := make([]hitSummary, len(hits))
	for i, h := range hits {
		out[i] = hitSummary{h.Model.ID, h.Score}
	}
	return out
}

// TestSearch_LocalAndSQLPathsAgree: the in-process read path, the SQL read path
// a remote session takes, and the SQL path a local transaction takes return the
// same ranked models with the same scores, for every search kind and with RRF
// tuning applied.
func TestSearch_LocalAndSQLPathsAgree(t *testing.T) {
	ctx := context.Background()
	local, remote := openLocal(t), openRemote(t)
	seedArticles(t, local)
	seedArticles(t, remote)
	runs := map[string]func(s *search.Searcher[article]) ([]search.Hit[article], error){
		"Vector": func(s *search.Searcher[article]) ([]search.Hit[article], error) {
			return s.Vector(ctx, []float32{0.9, 0.2, 0}, 3)
		},
		"FullText": func(s *search.Searcher[article]) ([]search.Hit[article], error) {
			return s.FullText(ctx, search.Or(search.Term("fox"), search.Term("dog")), 3)
		},
		"Hybrid": func(s *search.Searcher[article]) ([]search.Hit[article], error) {
			return s.Hybrid(ctx, []float32{0, 1, 0}, search.Term("fox"), 3)
		},
		"Hybrid tuned": func(s *search.Searcher[article]) ([]search.Hit[article], error) {
			return s.Hybrid(ctx, []float32{0, 1, 0}, search.Term("fox"), 2, search.WithFusionK(10), search.WithFusionWeights(1, 3))
		},
	}
	for name, run := range runs {
		want, err := run(search.For[article](local))
		if err != nil || len(want) == 0 {
			t.Fatalf("%s local = %v, %v", name, want, err)
		}
		got, err := run(search.For[article](remote))
		if err != nil {
			t.Fatalf("%s remote: %v", name, err)
		}
		if !slices.Equal(summarize(got), summarize(want)) {
			t.Errorf("%s remote = %v, local = %v", name, summarize(got), summarize(want))
		}
		var inTx []search.Hit[article]
		if err := liteorm.Transaction(ctx, local, func(tx *liteorm.Tx) error {
			inTx, err = run(search.For[article](tx))
			return err
		}); err != nil {
			t.Fatalf("%s in transaction: %v", name, err)
		}
		if !slices.Equal(summarize(inTx), summarize(want)) {
			t.Errorf("%s in transaction = %v, local = %v", name, summarize(inTx), summarize(want))
		}
	}
}

// The low-level Hybrid over Vector and FullText handles fuses the same way as
// the typed Hybrid.
func TestHybrid_HandlesMatchTyped(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	seedArticles(t, db)
	v, err := search.OpenVector(db, "articles_vec", 3, search.L2)
	if err != nil {
		t.Fatal(err)
	}
	f, err := search.OpenFullText(db, "articles_fts", "title", "body")
	if err != nil {
		t.Fatal(err)
	}
	scored, err := search.Hybrid(ctx, v, f, []float32{0, 1, 0}, search.Term("fox"), 3, search.WithFusionK(10))
	if err != nil {
		t.Fatal(err)
	}
	hits, err := search.For[article](db).Hybrid(ctx, []float32{0, 1, 0}, search.Term("fox"), 3, search.WithFusionK(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(scored) != len(hits) {
		t.Fatalf("Hybrid = %v, typed = %v", scored, summarize(hits))
	}
	for i := range scored {
		if scored[i].Key != hits[i].Model.ID || scored[i].Score != hits[i].Score {
			t.Errorf("rank %d: Hybrid = %+v, typed = %+v", i, scored[i], summarize(hits)[i])
		}
	}
}

// TestSearch_RemoteStringKeyVector: a vector index keyed by a string primary key
// searches over a remote session as it does locally.
func TestSearch_RemoteStringKeyVector(t *testing.T) {
	ctx := context.Background()
	for name, db := range map[string]*liteorm.DB{"local": openLocal(t), "remote": openRemote(t)} {
		if err := orm.AutoMigrate[kbDoc](ctx, db); err != nil {
			t.Fatalf("%s AutoMigrate: %v", name, err)
		}
		repo := orm.NewRepo[kbDoc](db)
		for _, d := range []*kbDoc{
			{Slug: "fox", Title: "Fox", Embedding: []float32{1, 0, 0}},
			{Slug: "dog", Title: "Dog", Embedding: []float32{0, 1, 0}},
		} {
			if err := repo.Create(ctx, d); err != nil {
				t.Fatalf("%s create %s: %v", name, d.Slug, err)
			}
		}
		near, err := search.For[kbDoc](db).Vector(ctx, []float32{0.1, 1, 0}, 2)
		if err != nil {
			t.Fatalf("%s KNN: %v", name, err)
		}
		if len(near) != 2 || near[0].Model.Slug != "dog" || near[1].Model.Slug != "fox" {
			t.Fatalf("%s string-key KNN = %+v, want dog then fox", name, near)
		}
	}
}
