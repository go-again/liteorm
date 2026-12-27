package query

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestColumnOfQualifiesEveryRendering renders every Column method with Of("t")
// and asserts the qualified "t"."col" form on all four dialects.
func TestColumnOfQualifiesEveryRendering(t *testing.T) {
	ctx := context.Background()
	c := Col[int64]("age").Of("t")
	s := Col[string]("name").Of("t")
	pred := func(p Predicate) func(dialect.Dialect) string {
		return func(d dialect.Dialect) string { q, _ := p.render(d); return q }
	}
	expr := func(f Expr) func(dialect.Dialect) string {
		return func(d dialect.Dialect) string { q, _ := f.render(d); return q }
	}
	terminal := func(run func(sess *fakeSession) error) func(dialect.Dialect) string {
		return func(d dialect.Dialect) string {
			fs := &fakeSession{d: d}
			if err := run(fs); err != nil {
				return "error: " + err.Error()
			}
			return fs.queries[0]
		}
	}
	cases := []struct {
		name   string
		col    string
		render func(dialect.Dialect) string
	}{
		{"Eq", "age", pred(c.Eq(1))},
		{"Ne", "age", pred(c.Ne(1))},
		{"Gt", "age", pred(c.Gt(1))},
		{"Ge", "age", pred(c.Ge(1))},
		{"Lt", "age", pred(c.Lt(1))},
		{"Le", "age", pred(c.Le(1))},
		{"Like", "name", pred(s.Like("a%"))},
		{"HasPrefix", "name", pred(s.HasPrefix("a"))},
		{"HasSuffix", "name", pred(s.HasSuffix("a"))},
		{"Contains", "name", pred(s.Contains("a"))},
		{"EqCol", "age", pred(c.EqCol(Col[int64]("age")))},
		{"In", "age", pred(c.In(1, 2))},
		{"NotIn", "age", pred(c.NotIn(1, 2))},
		{"IsNull", "age", pred(c.IsNull())},
		{"IsNotNull", "age", pred(c.IsNotNull())},
		{"InSubquery", "age", pred(c.InSubquery(Select[tdoc](mockSession{d: sqlgen.SQLite}).Project("id")))},
		{"NotInSubquery", "age", pred(c.NotInSubquery(Select[tdoc](mockSession{d: sqlgen.SQLite}).Project("id")))},
		{"Expr", "age", expr(c.Expr())},
		{"Asc", "age", func(d dialect.Dialect) string { return Asc(c).renderInto(d, false, "") }},
		{"Desc", "age", func(d dialect.Dialect) string { return Desc(c).renderInto(d, false, "") }},
		{"SumAs", "age", expr(SumAs(c, "x"))},
		{"AvgAs", "age", expr(AvgAs(c, "x"))},
		{"MinAs", "age", expr(MinAs(c, "x"))},
		{"MaxAs", "age", expr(MaxAs(c, "x"))},
		{"CountAs", "age", expr(CountAs(c, "x"))},
		{"Lag", "age", expr(Lag(c, 1).Over(NewWindow(), "x"))},
		{"Lead", "age", expr(Lead(c, 1).Over(NewWindow(), "x"))},
		{"WindowSum", "age", expr(WindowSum(c).Over(NewWindow(), "x"))},
		{"WindowAvg", "age", expr(WindowAvg(c).Over(NewWindow(), "x"))},
		{"WindowCount", "age", expr(WindowCount(c).Over(NewWindow(), "x"))},
		{"WindowMin", "age", expr(WindowMin(c).Over(NewWindow(), "x"))},
		{"WindowMax", "age", expr(WindowMax(c).Over(NewWindow(), "x"))},
		{"Window.OrderBy", "age", expr(RowNumber().Over(NewWindow().OrderBy(Asc(c)), "x"))},
		{"Window.PartitionBy", "age", expr(RowNumber().Over(NewWindow().PartitionBy(c.Expr()), "x"))},
		{"Sum", "age", terminal(func(fs *fakeSession) error { _, err := Sum(ctx, Select[tuser](fs), c); return err })},
		{"Avg", "age", terminal(func(fs *fakeSession) error { _, err := Avg(ctx, Select[tuser](fs), c); return err })},
		{"Min", "age", terminal(func(fs *fakeSession) error { _, err := Min(ctx, Select[tuser](fs), c); return err })},
		{"Max", "age", terminal(func(fs *fakeSession) error { _, err := Max(ctx, Select[tuser](fs), c); return err })},
		{"CountCol", "age", terminal(func(fs *fakeSession) error { _, err := CountCol(ctx, Select[tuser](fs), c); return err })},
		{"Pluck", "age", terminal(func(fs *fakeSession) error { _, err := Pluck(ctx, Select[tuser](fs), c); return err })},
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		for _, tc := range cases {
			want := string(d.QuoteIdent(nil, "t")) + "." + string(d.QuoteIdent(nil, tc.col))
			if got := tc.render(d); !strings.Contains(got, want) {
				t.Errorf("%s/%s: %s does not contain %s", d.Name(), tc.name, got, want)
			}
		}
	}
}
