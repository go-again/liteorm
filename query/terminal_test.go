package query

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// TestFirstLeavesBuilderUnchanged: First limits only its own statement, so All on
// the same builder afterwards reads every row.
func TestFirstLeavesBuilderUnchanged(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"id", "name"}, data: [][]any{{int64(1), "a"}, {int64(2), "b"}, {int64(3), "c"}}}
	}}
	b := Select[tuser](fs).Filter(Col[int]("age").Gt(1))
	if _, err := b.First(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fs.queries[0], "LIMIT") {
		t.Fatalf("First should limit its statement: %s", fs.queries[0])
	}
	all, err := b.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fs.queries[1], "LIMIT") {
		t.Errorf("All after First carries First's limit: %s", fs.queries[1])
	}
	if len(all) != 3 {
		t.Errorf("All after First returned %d rows, want 3", len(all))
	}
}

// TestTerminalsLeaveBuilderUnchanged: no terminal changes the statement the
// builder renders afterwards.
func TestTerminalsLeaveBuilderUnchanged(t *testing.T) {
	ctx := context.Background()
	age := Col[int]("age")
	terminals := map[string]func(b *SelectBuilder[tuser]) error{
		"All": func(b *SelectBuilder[tuser]) error { _, err := b.All(ctx); return err },
		"First": func(b *SelectBuilder[tuser]) error {
			if _, err := b.First(ctx); !errors.Is(err, liteorm.ErrNoRows) {
				return err
			}
			return nil
		},
		"Iter": func(b *SelectBuilder[tuser]) error {
			for _, err := range b.Iter(ctx) {
				return err
			}
			return nil
		},
		"Count":     func(b *SelectBuilder[tuser]) error { _, err := b.Count(ctx); return err },
		"Exists":    func(b *SelectBuilder[tuser]) error { _, err := b.Exists(ctx); return err },
		"Pluck":     func(b *SelectBuilder[tuser]) error { _, err := Pluck(ctx, b, age); return err },
		"PluckExpr": func(b *SelectBuilder[tuser]) error { _, err := PluckExpr[tuser, int](ctx, b, "age"); return err },
		"PluckExprFirst": func(b *SelectBuilder[tuser]) error {
			_, err := PluckExprFirst[tuser, int](ctx, b, "age")
			return err
		},
		"Into": func(b *SelectBuilder[tuser]) error {
			type agg struct{ S int }
			_, err := Into[tuser, agg](ctx, b, SumAs(age, "s"))
			return err
		},
		"Sum":      func(b *SelectBuilder[tuser]) error { _, err := Sum(ctx, b, age); return err },
		"Avg":      func(b *SelectBuilder[tuser]) error { _, err := Avg(ctx, b, age); return err },
		"Min":      func(b *SelectBuilder[tuser]) error { _, err := Min(ctx, b, age); return err },
		"Max":      func(b *SelectBuilder[tuser]) error { _, err := Max(ctx, b, age); return err },
		"CountCol": func(b *SelectBuilder[tuser]) error { _, err := CountCol(ctx, b, age); return err },
	}
	for name, run := range terminals {
		t.Run(name, func(t *testing.T) {
			fs := &fakeSession{d: sqlgen.Postgres}
			b := Select[tuser](fs).Filter(age.Gt(1)).Where("name <> ?", "x").OrderBy(Asc(age)).Offset(2)
			before, beforeArgs, err := b.buildSQL()
			if err != nil {
				t.Fatal(err)
			}
			if err := run(b); err != nil {
				t.Fatal(err)
			}
			after, afterArgs, err := b.buildSQL()
			if err != nil {
				t.Fatal(err)
			}
			if after != before || len(afterArgs) != len(beforeArgs) {
				t.Errorf("%s changed the builder:\nbefore %s %v\nafter  %s %v", name, before, beforeArgs, after, afterArgs)
			}
		})
	}
}

// TestTerminalStatements pins the statement each terminal runs, its args, and
// the value it scans back: row terminals keep the builder's order and paging,
// whole-set aggregates and Count drop them, and a grouped Count counts over a
// derived table.
func TestTerminalStatements(t *testing.T) {
	ctx := context.Background()
	age := Col[int]("age")
	const where = ` FROM "users" WHERE (name <> $1) AND "age" > $2`
	const tail = ` ORDER BY "age" ASC LIMIT 5 OFFSET 2`
	scalar := func(v any) func(string, []any) *fakeRows {
		return func(string, []any) *fakeRows { return &fakeRows{cols: []string{"v"}, data: [][]any{{v}}} }
	}
	cases := []struct {
		name   string
		rows   func(string, []any) *fakeRows
		run    func(b *SelectBuilder[tuser]) (any, error)
		want   string
		result any
	}{
		{"All", nil, func(b *SelectBuilder[tuser]) (any, error) { r, err := b.All(ctx); return len(r), err },
			`SELECT "users"."id", "users"."name", "users"."age", "users"."email"` + where + tail, 0},
		{"Iter", nil, func(b *SelectBuilder[tuser]) (any, error) {
			n := 0
			for _, err := range b.Iter(ctx) {
				if err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		}, `SELECT "users"."id", "users"."name", "users"."age", "users"."email"` + where + tail, 0},
		{"Count", scalar(int64(7)), func(b *SelectBuilder[tuser]) (any, error) { return b.Count(ctx) },
			`SELECT count(*)` + where, int64(7)},
		{"Count grouped", scalar(int64(3)), func(b *SelectBuilder[tuser]) (any, error) { return b.GroupBy(RawExpr("age")).Count(ctx) },
			`SELECT count(*) FROM (SELECT "users"."id", "users"."name", "users"."age", "users"."email"` + where + ` GROUP BY age) AS "_cnt"`, int64(3)},
		{"Count no rows", func(string, []any) *fakeRows { return &fakeRows{} }, func(b *SelectBuilder[tuser]) (any, error) { return b.Count(ctx) },
			`SELECT count(*)` + where, int64(0)},
		{"Exists", scalar(int64(1)), func(b *SelectBuilder[tuser]) (any, error) { return b.Exists(ctx) },
			`SELECT count(*)` + where, true},
		{"Pluck", scalar(int64(4)), func(b *SelectBuilder[tuser]) (any, error) { return Pluck(ctx, b, age) },
			`SELECT "age"` + where + tail, []int{4}},
		{"PluckExpr", scalar(int64(9)), func(b *SelectBuilder[tuser]) (any, error) {
			return PluckExpr[tuser, int](ctx, b, "age + ?", 1)
		}, `SELECT age + $1 FROM "users" WHERE (name <> $2) AND "age" > $3` + tail, []int{9}},
		{"Into", scalar(int64(11)), func(b *SelectBuilder[tuser]) (any, error) {
			type agg struct{ V int }
			r, err := Into[tuser, agg](ctx, b, SumAs(age, "v"))
			if len(r) != 1 {
				return len(r), err
			}
			return r[0].V, err
		}, `SELECT SUM("age") AS "v"` + where + tail, 11},
		{"Sum", scalar(int64(12)), func(b *SelectBuilder[tuser]) (any, error) { return Sum(ctx, b, age) },
			`SELECT SUM("age")` + where, 12},
		{"Sum null", scalar(nil), func(b *SelectBuilder[tuser]) (any, error) { return Sum(ctx, b, age) },
			`SELECT SUM("age")` + where, 0},
		{"Avg", scalar(2.5), func(b *SelectBuilder[tuser]) (any, error) { return Avg(ctx, b, age) },
			`SELECT AVG("age")` + where, 2.5},
		{"CountCol", scalar(int64(5)), func(b *SelectBuilder[tuser]) (any, error) { return CountCol(ctx, b, age) },
			`SELECT COUNT("age")` + where, int64(5)},
	}
	for _, c := range cases {
		fs := &fakeSession{d: sqlgen.Postgres, result: c.rows}
		b := Select[tuser](fs).Filter(age.Gt(1)).Where("name <> ?", "x").OrderBy(Asc(age)).Limit(5).Offset(2)
		got, err := c.run(b)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if len(fs.queries) != 1 || fs.queries[0] != c.want {
			t.Errorf("%s ran %q, want %q", c.name, fs.queries, c.want)
		}
		if !reflect.DeepEqual(got, c.result) {
			t.Errorf("%s = %#v, want %#v", c.name, got, c.result)
		}
		wantArgs := []any{"x", 1}
		if c.name == "PluckExpr" {
			wantArgs = []any{1, "x", 1}
		}
		if len(fs.args) == 1 && !reflect.DeepEqual(fs.args[0], wantArgs) {
			t.Errorf("%s args = %v, want %v", c.name, fs.args[0], wantArgs)
		}
	}
}
