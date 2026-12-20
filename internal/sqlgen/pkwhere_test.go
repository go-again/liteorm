package sqlgen

import (
	"slices"
	"testing"
)

func TestEqExprs(t *testing.T) {
	got := EqExprs(MSSQL, []string{"tenant", "code"}, []any{int64(1), "c"})
	want := []Expr{{SQL: "[tenant] = ?", Args: []any{int64(1)}}, {SQL: "[code] = ?", Args: []any{"c"}}}
	if !slices.EqualFunc(got, want, func(a, b Expr) bool { return a.SQL == b.SQL && slices.Equal(a.Args, b.Args) }) {
		t.Errorf("EqExprs = %v, want %v", got, want)
	}
	if got := EqExprs(SQLite, nil, nil); len(got) != 0 {
		t.Errorf("EqExprs over no columns = %v, want none", got)
	}
}
