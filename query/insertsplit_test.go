package query

import (
	"context"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type splitRow struct {
	A, B, C, D, E int64
}

type splitOne struct{ A int64 }

// insertStatements returns the bind counts of the INSERTs that InsertMany splits
// n rows of T into on d.
func insertStatements[T any](t *testing.T, d dialect.Dialect, n int) []int {
	t.Helper()
	f := &fakeSession{d: d}
	if err := NewRepo[T](f).InsertMany(context.Background(), make([]T, n)); err != nil {
		t.Fatalf("%s: %v", d.Name(), err)
	}
	var binds []int
	for _, a := range f.args {
		binds = append(binds, len(a))
	}
	return binds
}

// TestInsertManySplitsPerDialect: 5,000 rows go out in as few statements as the
// dialect's caps allow, and every row is bound.
func TestInsertManySplitsPerDialect(t *testing.T) {
	for _, c := range []struct {
		d               dialect.Dialect
		wide, wideBinds int // statements for five columns, and the largest one's binds
		narrow          int // statements for one column
	}{
		{sqlgen.SQLite, 28, 900, 6},
		{sqlgen.Postgres, 3, 10000, 1},
		{sqlgen.MySQL, 3, 10000, 1},
		{sqlgen.MSSQL, 13, 2000, 5}, // a T-SQL VALUES list holds 1000 rows
	} {
		wide, narrow := insertStatements[splitRow](t, c.d, 5000), insertStatements[splitOne](t, c.d, 5000)
		if len(wide) != c.wide || wide[0] != c.wideBinds {
			t.Errorf("%s: five columns took %d statements of up to %d binds, want %d of up to %d", c.d.Name(), len(wide), wide[0], c.wide, c.wideBinds)
		}
		if len(narrow) != c.narrow {
			t.Errorf("%s: one column took %d statements, want %d", c.d.Name(), len(narrow), c.narrow)
		}
		total := 0
		for _, n := range wide {
			total += n
		}
		if total != 25000 {
			t.Errorf("%s: bound %d values, want 25000", c.d.Name(), total)
		}
	}
}
