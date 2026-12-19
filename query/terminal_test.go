package query

import (
	"context"
	"errors"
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
			b := Select[tuser](fs).Filter(age.Gt(1)).Where("name <> ?", "x").Order(Asc(age)).Offset(2)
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
