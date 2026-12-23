package query

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type arrayRow struct {
	ID   int64
	Tags []string
}

type fixedArrayRow struct {
	ID   int64
	Nums [3]int
}

type byteArrayRow struct {
	ID  int64
	Key [16]byte `orm:"key,type:uuid"`
}

type mapRow struct {
	ID    int64
	Attrs map[string]int
}

// tryInsert inserts row on dialect d and returns the statements that ran and the
// error.
func tryInsert[T any](d dialect.Dialect, row T) ([]string, error) {
	f := &fakeSession{d: d, affected: 1}
	err := NewRepo[T](f).Insert(context.Background(), &row)
	return f.queries, err
}

// TestSliceFieldNeedsNativeArrays: a slice or fixed-size array field with no
// codec is written as it is on a backend with native array columns and refused
// before any SQL on the others; a map field with no codec is refused on every
// backend.
func TestSliceFieldNeedsNativeArrays(t *testing.T) {
	ctx := context.Background()
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		arrays := d.Features().Has(dialect.FeatArray)
		for field, insert := range map[string]func() ([]string, error){
			"Tags": func() ([]string, error) { return tryInsert(d, arrayRow{Tags: []string{"a"}}) },
			"Nums": func() ([]string, error) { return tryInsert(d, fixedArrayRow{Nums: [3]int{1, 2, 3}}) },
			"Key":  func() ([]string, error) { return tryInsert(d, byteArrayRow{Key: [16]byte{1}}) },
		} {
			ran, err := insert()
			refused := err != nil && strings.Contains(err.Error(), "field "+field+":")
			if arrays && (refused || len(ran) == 0) {
				t.Errorf("%s: field %s refused: %v", d.Name(), field, err)
			}
			if !arrays && (!refused || len(ran) != 0) {
				t.Errorf("%s: field %s: %v after %q; want it refused before any SQL", d.Name(), field, err, ran)
			}
		}
		f := &fakeSession{d: d, affected: 1}
		err := NewRepo[mapRow](f).Insert(ctx, &mapRow{Attrs: map[string]int{"a": 1}})
		if err == nil || !strings.Contains(err.Error(), "field Attrs:") || len(f.queries) != 0 {
			t.Errorf("%s: map field: %v after %q; want it refused before any SQL", d.Name(), err, f.queries)
		}
	}
}
