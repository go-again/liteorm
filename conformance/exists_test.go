package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

type existsItem struct {
	ID   int64  `orm:"id,pk"`
	Grp  int64  `orm:"grp"`
	Name string `orm:"name,type:varchar(20)"`
}

func (existsItem) TableName() string { return "exists_items" }

// TestExistsAllBackends: Exists answers for every shape of query what a count of its
// rows above zero says, on every backend, though it reads one row of them.
func TestExistsAllBackends(t *testing.T) {
	ctx := context.Background()
	id, grp, name := query.Col[int64]("id"), query.Col[int64]("grp"), query.Col[string]("name")
	type builder = *query.SelectBuilder[existsItem]
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS exists_items",
				"CREATE TABLE exists_items (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL, name VARCHAR(20) NOT NULL)",
				"INSERT INTO exists_items (id, grp, name) VALUES (1, 1, 'a'), (2, 1, 'b'), (3, 2, 'c')")
			t.Cleanup(func() { _, _ = b.db.Exec(ctx, "DROP TABLE IF EXISTS exists_items") })
			sel := func(s liteorm.Session) builder { return query.Select[existsItem](s) }
			d := b.db.Dialect()
			quote := func(s string) string { return string(d.QuoteIdent(nil, s)) }
			for shape, q := range map[string]func(n int64) builder{
				"plain":    func(n int64) builder { return sel(b.db).Filter(grp.Eq(n)) },
				"ordered":  func(n int64) builder { return sel(b.db).Filter(grp.Eq(n)).OrderBy(query.Desc(name)) },
				"paged":    func(n int64) builder { return sel(b.db).Filter(grp.Eq(n)).OrderBy(query.Asc(id)).Limit(1).Offset(7) },
				"distinct": func(n int64) builder { return sel(b.db).Distinct().Project(quote("grp")).Filter(grp.Eq(n)) },
				"grouped":  func(n int64) builder { return sel(b.db).Filter(grp.Eq(n)).GroupBy(grp.Expr()) },
				"grouped, with a list": func(n int64) builder {
					return sel(b.db).Project(quote("grp"), "count(*)").GroupBy(grp.Expr()).Having("count(*) > 0 AND grp = ?", n)
				},
				"having alone": func(n int64) builder {
					return sel(b.db).Filter(grp.Eq(n)).Having("count(*) > ?", 0)
				},
				"join": func(n int64) builder {
					return sel(b.db).Join("JOIN exists_items o ON o.id = exists_items.id").Filter(grp.Of("exists_items").Eq(n))
				},
				"join, same names": func(n int64) builder {
					return sel(b.db).Project("exists_items.id", "o.id").Join("JOIN exists_items o ON o.id = exists_items.id").
						Where("o.grp = ?", n).UnionAll(sel(b.db).Project("id", "id").Filter(id.Eq(0)))
				},
				"compound": func(n int64) builder { return sel(b.db).Filter(id.Eq(0)).Union(sel(b.db).Filter(grp.Eq(n))) },
				"compound, paged": func(n int64) builder {
					return sel(b.db).Filter(id.Eq(0)).UnionAll(sel(b.db).Filter(grp.Eq(n))).OrderBy(query.Desc(name)).Limit(1).Offset(7)
				},
				"compound, limit 0": func(n int64) builder {
					return sel(b.db).Filter(id.Eq(0)).UnionAll(sel(b.db).Filter(grp.Eq(n))).Limit(0)
				},
				"subquery": func(n int64) builder {
					return query.FromSubquery[existsItem](b.db, "s", sel(b.db).Filter(grp.Eq(n)))
				},
				"cte": func(n int64) builder {
					return sel(b.db).WithCTE("w", sel(b.db).Filter(grp.Eq(n))).From("w")
				},
				"cte under a compound": func(n int64) builder {
					return sel(b.db).WithCTE("w", sel(b.db).Filter(grp.Eq(n))).From("w").Union(sel(b.db).Filter(id.Eq(0)))
				},
			} {
				for n, want := range map[int64]bool{1: true, 2: true, 3: false} {
					if got, err := q(n).Exists(ctx); err != nil || got != want {
						t.Errorf("%s: Exists for group %d = %v, %v; want %v", shape, n, got, err, want)
					}
				}
			}
		})
	}
}
