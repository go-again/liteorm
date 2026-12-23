package search_test

import (
	"context"
	"slices"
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

// TestPrefix_MatchesLiterally: Prefix escapes FTS5 syntax in its input, like
// the other builders: a column filter, an operator, a quote or punctuation in
// it is text to find, and only the last word is a prefix.
func TestPrefix_MatchesLiterally(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	f, err := search.NewFullText(ctx, db, "prefix_fts")
	if err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"public note", "secret plan", "pub or section", "c++ rocks", `say "hello" world`} {
		if err := f.Add(ctx, int64(i+1), body); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		in   string
		want []int64
	}{
		{"sec", []int64{2, 3}},
		{"SEC", []int64{2, 3}},
		{"public no", []int64{1}},
		{"no public", nil},
		{"body:sec", nil},
		{"pub OR sec", []int64{3}},
		{`pub" OR "sec`, []int64{3}},
		{"pub* sec", nil},
		{"^sec", []int64{2, 3}},
		{"NOT", []int64{1}}, // "note"
		{"NEAR(pub sec)", nil},
		{"c++", []int64{4}},
		{`"hel`, []int64{5}},
		{"(", nil},
		{"", nil},
	} {
		got, err := f.Search(ctx, search.Prefix(c.in), 10)
		if err != nil {
			t.Errorf("Prefix(%q): %v", c.in, err)
			continue
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("Prefix(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	both, err := f.Search(ctx, search.And(search.Prefix("sec"), search.Not(search.Prefix("pl"), search.Prefix("zz"))), 10)
	if err != nil || !slices.Equal(both, []int64{2}) {
		t.Errorf("Prefix inside And and Not = %v, %v; want [2]", both, err)
	}
}

// InColumn takes the name of one column: FTS5 syntax in it can't widen or
// replace the query, and a name the index has no column for is an error.
func TestInColumn_NameIsLiteral(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	seedArticles(t, db)
	hits, err := search.For[article](db).FullText(ctx, search.InColumn("title", search.Term("fox")), 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("InColumn(title) = %v, %v; want hits", ids(hits), err)
	}
	for _, name := range []string{"title: fox OR body", "nosuch", ""} {
		if hits, err := search.For[article](db).FullText(ctx, search.InColumn(name, search.Term("fox")), 5); err == nil {
			t.Errorf("InColumn(%q) ran as a query and matched %v", name, ids(hits))
		}
	}
}
