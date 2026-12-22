package search_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// search.Metric, orm.Metric and dialect.VectorMetric are one type.
var (
	_ orm.Metric           = search.Cosine
	_ search.Metric        = orm.L1
	_ dialect.VectorMetric = search.Hamming
)

// The low-level handles take the shared metric type, including orm's constants,
// and refuse a value outside the set before creating anything.
func TestVector_MetricType(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	v, err := search.NewVector(ctx, db, "m_vec", 2, orm.L1)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Add(ctx, 1, []float32{1, 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := search.OpenVector(db, "m_vec", 2, search.L1); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"NewVector":  func() error { _, err := search.NewVector(ctx, db, "bad_vec", 2, search.Metric(9)); return err },
		"OpenVector": func() error { _, err := search.OpenVector(db, "m_vec", 2, search.Metric(9)); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "unknown vector metric") {
			t.Errorf("%s with Metric(9): err = %v", name, err)
		}
	}
	g, _ := sqlite.Native(db)
	var n int
	if err := g.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name = 'bad_vec'").Scan(&n); err != nil || n != 0 {
		t.Errorf("NewVector with an unknown metric: table count %d, %v; want 0", n, err)
	}
}

// RawQuery passes FTS5 query syntax through unchanged.
func TestRawQuery(t *testing.T) {
	if got := search.RawQuery(`title:fox NOT dog`).Build(); got != `title:fox NOT dog` {
		t.Errorf("RawQuery.Build() = %q", got)
	}
	ctx := context.Background()
	db := openLocal(t)
	seedArticles(t, db)
	hits, err := search.For[article](db).FullText(ctx, search.RawQuery(`title:fox NOT dog`), 5)
	if err != nil || len(hits) != 1 || hits[0].Model.ID != 1 {
		t.Fatalf("FullText(RawQuery) = %v, %v; want [1]", ids(hits), err)
	}
}

// The spellfix bounds cap a correction search.
func TestSpellfix_CorrectBounds(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	sf, err := search.NewSpellfix(ctx, db, "bounds_vocab")
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.Add(ctx, "kennedy", "kenneth", "kent"); err != nil {
		t.Fatal(err)
	}
	all, err := sf.Correct(ctx, "kenedy", search.WithCorrectDistance(4))
	if err != nil || len(all) < 2 || all[0].Word != "kennedy" {
		t.Fatalf("Correct = %+v, %v; want kennedy first of several", all, err)
	}
	one, err := sf.Correct(ctx, "kenedy", search.WithCorrectDistance(4), search.WithCorrectLimit(1))
	if err != nil || len(one) != 1 || one[0].Word != "kennedy" {
		t.Fatalf("Correct with limit 1 = %+v, %v", one, err)
	}
}
