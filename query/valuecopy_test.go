package query

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/internal/sqlgen"
)

type vcRow struct {
	ID int64
	A  int64
	B  int64
}

// TestValueCopies: two copies of one builder go their own ways, whatever they share.
func TestValueCopies(t *testing.T) {
	ctx := context.Background()
	a, b := Col[int64]("a"), Col[int64]("b")
	run := func(q *SelectBuilder[vcRow]) error { _, err := q.All(ctx); return err }
	sub := func(s *fakeSession, n int) Subquery { return Select[vcRow](s).Where("id < ?", n) }
	for name, step := range map[string]func(s *fakeSession, q *SelectBuilder[vcRow], n int){
		"Where":  func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.Where("a = ?", n) },
		"Filter": func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.Filter(a.Eq(int64(n))) },
		"Having": func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.GroupBy(a.Expr()).Having("a = ?", n) },
		"Join":   func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.Join("JOIN x ON x.id = ?", n) },
		"JoinSubquery": func(s *fakeSession, q *SelectBuilder[vcRow], n int) {
			q.JoinSubquery(CrossJoin, "x", sub(s, n), "")
		},
		"Union":      func(s *fakeSession, q *SelectBuilder[vcRow], n int) { q.Union(Select[vcRow](s).Where("id < ?", n)) },
		"WithCTE":    func(s *fakeSession, q *SelectBuilder[vcRow], n int) { q.WithCTE("c", sub(s, n)) },
		"OrderBy":    func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.OrderBy([]OrderTerm{Asc(a), Desc(b)}[n]) },
		"GroupBy":    func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.GroupBy([]Expr{a.Expr(), b.Expr()}[n]) },
		"Project":    func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.Project([]string{"a", "b"}[n]) },
		"DistinctOn": func(_ *fakeSession, q *SelectBuilder[vcRow], n int) { q.DistinctOn([]Expr{a.Expr(), b.Expr()}[n]) },
		"Lock": func(_ *fakeSession, q *SelectBuilder[vcRow], n int) {
			if n == 0 {
				q.ForUpdate().SkipLocked()
			} else {
				q.ForShare().NoWait()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			// alone is what the query sends when no copy is about.
			alone := func(steps, n int) (string, []any) {
				s := &fakeSession{d: sqlgen.Postgres}
				q := Select[vcRow](s)
				for range steps {
					step(s, q, 0)
				}
				step(s, q, n)
				if err := run(q); err != nil {
					t.Fatal(err)
				}
				return s.queries[0], s.args[0]
			}
			// The steps before the copies leave room at the end of the array for some counts.
			for steps := range 8 {
				s := &fakeSession{d: sqlgen.Postgres}
				q := Select[vcRow](s)
				for range steps {
					step(s, q, 0)
				}
				x, y := *q, *q
				step(s, &x, 0)
				step(s, &y, 1)
				for n, c := range []*SelectBuilder[vcRow]{&x, &y} {
					if err := run(c); err != nil {
						t.Fatal(err)
					}
					if sql, args := alone(steps, n); s.queries[n] != sql || !slices.Equal(s.args[n], args) {
						t.Errorf("copy %d after %d steps:\n got %s %v\nwant %s %v", n, steps, s.queries[n], s.args[n], sql, args)
					}
				}
			}
		})
	}
}

// TestValueCopiesOfWrites is TestValueCopies for the builders that write.
func TestValueCopiesOfWrites(t *testing.T) {
	ctx := context.Background()
	a := Col[int64]("a")
	s := &fakeSession{d: sqlgen.Postgres}
	exec := func(_ int64, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	up := Update[vcRow](s).Set(a.To(1)).Where("a > ?", 1).Where("a > ?", 2).Where("a > ?", 3).
		Filter(a.Gt(4)).Filter(a.Gt(5)).Filter(a.Gt(6))
	x, y := *up, *up
	x.Where("b = ?", 10).Filter(a.Lt(11))
	y.Where("b = ?", 20).Filter(a.Lt(21))
	exec(x.Exec(ctx))
	exec(y.Exec(ctx))
	set := Update[vcRow](s).Where("id = ?", 1).Set(Col[int64]("id").Unvalidated().To(0)).Set(a.Unvalidated().To(1)).Set(Col[int64]("c").Unvalidated().To(2))
	x, y = *set, *set
	x.Set(Col[int64]("b").To(10))
	y.Set(Col[int64]("b").To(20))
	exec(x.Exec(ctx))
	exec(y.Exec(ctx))
	del := Delete[vcRow](s).Where("a > ?", 1).Where("a > ?", 2).Where("a > ?", 3).Filter(a.Gt(4)).Filter(a.Gt(5)).Filter(a.Gt(6))
	v, w := *del, *del
	v.Where("b = ?", 10).Filter(a.Lt(11))
	w.Where("b = ?", 20).Filter(a.Lt(21))
	exec(v.Exec(ctx))
	exec(w.Exec(ctx))
	for i, own := range [][]any{{10, int64(11)}, {20, int64(21)}, {int64(10)}, {int64(20)}, {10, int64(11)}, {20, int64(21)}} {
		for _, arg := range own {
			if !slices.Contains(s.args[i], arg) {
				t.Errorf("%s %v lacks the argument %v", s.queries[i], s.args[i], arg)
			}
		}
	}
}
