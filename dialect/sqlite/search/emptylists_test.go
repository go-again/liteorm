package search_test

import (
	"path/filepath"
	"reflect"
	"testing"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// TestSearchWithoutHits: a search that finds nothing returns an empty slice, not nil, and
// so does a listing of the tables of an empty database.
func TestSearchWithoutHits(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "none.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	check := func(what string, got any, err error) {
		t.Helper()
		if v := reflect.ValueOf(got); err != nil || v.IsNil() || v.Len() != 0 {
			t.Errorf("%s = %#v, %v; want an empty slice", what, got, err)
		}
	}
	tables, err := orm.IntrospectTables(ctx, db)
	check("IntrospectTables", tables, err)

	if err := orm.AutoMigrate[article](ctx, db); err != nil {
		t.Fatal(err)
	}
	s, near, word := search.For[article](db), []float32{1, 0, 0}, search.Term("none")
	hits, err := s.Vector(ctx, near, 3)
	check("Vector", hits, err)
	hits, err = s.FullText(ctx, word, 3)
	check("FullText", hits, err)
	hits, err = s.Hybrid(ctx, near, word, 3)
	check("Hybrid", hits, err)

	sf, err := search.NewSpellfix(ctx, db, "vocab")
	if err != nil {
		t.Fatal(err)
	}
	words, err := sf.Correct(ctx, "kenedy")
	check("Correct", words, err)
}
