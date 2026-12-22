package query

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestIterRunsWhenRanged: building a sequence runs nothing, each range runs the
// query as it stood when Iter was called, and a build error is yielded once.
func TestIterRunsWhenRanged(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"id"}, data: [][]any{{int64(1)}, {int64(2)}}}
	}}
	b := Select[tuser](fs).Where("age > ?", 30)
	seq := b.Iter(ctx)
	b.Limit(1)
	if len(fs.queries) != 0 {
		t.Fatalf("Iter ran %q before the sequence was ranged", fs.queries)
	}
	for pass := 1; pass <= 2; pass++ {
		var ids []int64
		for u, err := range seq {
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, u.ID)
		}
		if len(ids) != 2 {
			t.Errorf("pass %d read %v, want both rows", pass, ids)
		}
		if len(fs.queries) != pass {
			t.Errorf("pass %d: %d statements ran", pass, len(fs.queries))
		}
	}
	if want := `SELECT "users"."id", "users"."name", "users"."age", "users"."email" FROM "users" WHERE age > ?`; fs.queries[1] != want {
		t.Errorf("ranged %q, want %q", fs.queries[1], want)
	}

	n := 0
	for _, err := range Select[tuser](fs).OrderBy(Asc(Col[int]("nope"))).Iter(ctx) {
		if n++; err == nil {
			t.Error("want the unknown-column error")
		}
	}
	if n != 1 || len(fs.queries) != 2 {
		t.Errorf("a query that can't be built yielded %d times and ran %d statements", n, len(fs.queries)-2)
	}
}
