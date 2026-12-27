package query

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestRawWithMarkers: the markers of a whole statement become the dialect's
// placeholders, and what only looks like one stays as it is.
func TestRawWithMarkers(t *testing.T) {
	ctx := context.Background()
	const in = `SELECT '?', "a?" /* ? */ FROM t WHERE a = ? AND b IN (?, ?) -- ?`
	for _, c := range []struct {
		d    dialect.Dialect
		want string
	}{
		{sqlgen.SQLite, in},
		{sqlgen.MySQL, in},
		{sqlgen.Postgres, `SELECT '?', "a?" /* ? */ FROM t WHERE a = $1 AND b IN ($2, $3) -- ?`},
		{sqlgen.MSSQL, `SELECT '?', "a?" /* ? */ FROM t WHERE a = @p1 AND b IN (@p2, @p3) -- ?`},
	} {
		s := &fakeSession{d: c.d, result: func(string, []any) *fakeRows {
			return &fakeRows{cols: []string{"id", "name"}, data: [][]any{{int64(1), "x"}}}
		}}
		args := []any{1, "b", nil}
		got, err := RawWithMarkers[tuser](ctx, s, in, args...)
		if err != nil || len(got) != 1 || got[0].Name != "x" {
			t.Errorf("%s: %v, %v", c.d.Name(), got, err)
		}
		if len(s.queries) != 1 || s.queries[0] != c.want || !slices.Equal(s.args[0], args) {
			t.Errorf("%s: sent %q with %v\nwant %q", c.d.Name(), s.queries, s.args, c.want)
		}
	}
}

// TestRawWithMarkersCountsThem: a statement whose markers are not as many as its
// arguments is not sent.
func TestRawWithMarkersCountsThem(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		q    string
		args []any
		want string // "" for a statement that is sent
	}{
		"too few":             {"SELECT a FROM t WHERE a = ?", nil, "1 ? markers for 0 arguments"},
		"too many":            {"SELECT a FROM t WHERE a = '?'", []any{1}, "0 ? markers for 1 arguments"},
		"an operator":         {"SELECT a FROM t WHERE data ? 'k' AND a = ?", []any{1}, "a ? that is an operator is written ??"},
		"a NUL byte":          {"SELECT a\x00", nil, "NUL"},
		"an escaped operator": {"SELECT a FROM t WHERE data ?? 'k' AND a = ?", []any{1}, ""},
		"a named argument":    {"SELECT a FROM t WHERE a = @a", []any{sql.Named("a", 1)}, ""},
	} {
		s := &fakeSession{d: sqlgen.Postgres}
		_, err := RawWithMarkers[int64](ctx, s, c.q, c.args...)
		_, execErr := ExecWithMarkers(ctx, s, c.q, c.args...)
		for form, err := range map[string]error{"RawWithMarkers": err, "ExecWithMarkers": execErr} {
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%s: %s: err = %v, want %q", name, form, err, c.want)
			}
		}
		if c.want != "" && len(s.queries) > 0 {
			t.Errorf("%s: the statement was sent", name)
		}
	}
}

// TestLiteralQuestionMarkInASubquery: an operator spelled with a ? keeps its
// meaning and its neighbors their numbers when the query around it renders the
// text again, twice for a subquery in a subquery.
func TestLiteralQuestionMarkInASubquery(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	id := Col[int64]("id")
	inner := Select[tdoc](pg).Project("id").Where("data ?? ?", "a").OrderBy(RawOrderTerm("data ? 'o'")).Limit(3)
	mid := Select[tdoc](pg).Project("id").Filter(id.InSubquery(inner)).Where("data ??| ?", "b")
	q, args, err := Select[tdoc](pg).Filter(id.InSubquery(mid)).Where("id > ?", 5).buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data ? $`, `data ?| $`, `ORDER BY data ? 'o'`, `id > $1`} {
		if !strings.Contains(q, want) {
			t.Errorf("%s\nlacks %s", q, want)
		}
	}
	if strings.Contains(q, "??") || len(args) != 3 || !slices.Contains(args, any("a")) {
		t.Errorf("%s\nargs %v", q, args)
	}
}
