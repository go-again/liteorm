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
	field := func(f Field) func(dialect.Dialect) string {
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
		{"InQuery", "age", pred(c.InQuery(Select[tdoc](mockSession{d: sqlgen.SQLite}).Project("id")))},
		{"NotInQuery", "age", pred(c.NotInQuery(Select[tdoc](mockSession{d: sqlgen.SQLite}).Project("id")))},
		{"Field", "age", field(c.Field())},
		{"Asc", "age", func(d dialect.Dialect) string { return Asc(c).renderInto(d) }},
		{"Desc", "age", func(d dialect.Dialect) string { return Desc(c).renderInto(d) }},
		{"SumAs", "age", field(SumAs(c, "x"))},
		{"AvgAs", "age", field(AvgAs(c, "x"))},
		{"MinAs", "age", field(MinAs(c, "x"))},
		{"MaxAs", "age", field(MaxAs(c, "x"))},
		{"CountAs", "age", field(CountAs(c, "x"))},
		{"Lag", "age", field(Lag(c, 1).Over(Over(), "x"))},
		{"Lead", "age", field(Lead(c, 1).Over(Over(), "x"))},
		{"WindowSum", "age", field(WindowSum(c).Over(Over(), "x"))},
		{"WindowAvg", "age", field(WindowAvg(c).Over(Over(), "x"))},
		{"WindowCount", "age", field(WindowCount(c).Over(Over(), "x"))},
		{"WindowMin", "age", field(WindowMin(c).Over(Over(), "x"))},
		{"WindowMax", "age", field(WindowMax(c).Over(Over(), "x"))},
		{"Over.OrderBy", "age", field(RowNumber().Over(Over().OrderBy(Asc(c)), "x"))},
		{"Over.PartitionBy", "age", field(RowNumber().Over(Over().PartitionBy(c.Field()), "x"))},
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
