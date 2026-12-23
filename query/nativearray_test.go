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

type mapRow struct {
	ID    int64
	Attrs map[string]int
}

// TestSliceFieldNeedsNativeArrays: a slice field with no codec is written as it
// is on a backend with native array columns and refused before any SQL on the
// others; a map field with no codec is refused on every backend.
func TestSliceFieldNeedsNativeArrays(t *testing.T) {
	ctx := context.Background()
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		arrays := d.Features().Has(dialect.FeatArray)
		f := &fakeSession{d: d, affected: 1}
		err := NewRepo[arrayRow](f).Insert(ctx, &arrayRow{Tags: []string{"a"}})
		if arrays && err != nil && strings.Contains(err.Error(), "field Tags:") {
			t.Errorf("%s: slice field refused: %v", d.Name(), err)
		}
		if !arrays && (err == nil || !strings.Contains(err.Error(), "field Tags:") || len(f.queries) != 0) {
			t.Errorf("%s: slice field: %v after %q; want it refused before any SQL", d.Name(), err, f.queries)
		}
		f = &fakeSession{d: d, affected: 1}
		err = NewRepo[mapRow](f).Insert(ctx, &mapRow{Attrs: map[string]int{"a": 1}})
		if err == nil || !strings.Contains(err.Error(), "field Attrs:") || len(f.queries) != 0 {
			t.Errorf("%s: map field: %v after %q; want it refused before any SQL", d.Name(), err, f.queries)
		}
	}
}
