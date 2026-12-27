package conformance_test

import (
	"fmt"
	"slices"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type cpItem struct {
	ID    int64 `orm:"id,pk,noauto"`
	Score int64
}

func (cpItem) TableName() string { return "cp_items" }

// TestProjectedCompound: Into, Pluck and PluckRaw read their expressions of the rows of the
// whole set operation, also when they are as many as the model's columns, in another order.
func TestProjectedCompound(t *testing.T) {
	ctx := t.Context()
	id, score := query.Col[int64]("id"), query.Col[int64]("score")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cp_items")
			t.Cleanup(func() { dropTables(t, b.db, "cp_items") })
			execAll(t, b.db, "CREATE TABLE cp_items (id integer, score integer)", "INSERT INTO cp_items VALUES (1, 10), (2, 20), (3, 30)")
			one := func(n int64) *query.SelectBuilder[cpItem] { return query.Select[cpItem](b.db).Filter(id.Eq(n)) }
			both := func() *query.SelectBuilder[cpItem] { return one(1).Union(one(3)) }
			check := func(what string, got any, err error, want any) {
				t.Helper()
				if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s: %v, %v; want %v", what, got, err, want)
				}
			}
			rows, err := query.Into[cpItem, cpItem](ctx, both().OrderBy(query.Desc(score)), query.Name("score"), query.Name("id"))
			check("Into, columns in another order", rows, err, []cpItem{{3, 30}, {1, 10}})
			total, err := query.Into[cpItem, struct{ Total int64 }](ctx, both(), query.SumAs(score, "total"))
			check("Into, an aggregate", total, err, []struct{ Total int64 }{{40}})
			scores, err := query.Pluck(ctx, both().OrderBy(query.Asc(id)).Limit(1), score)
			check("Pluck", scores, err, []int64{10})
			highest, err := query.PluckRawFirst[cpItem, int64](ctx, both(), "MAX(score)")
			check("PluckRawFirst", highest, err, 30)
			first, err := query.PluckRawFirst[cpItem, int64](ctx, both().OrderBy(query.Desc(score)), "score + 1")
			check("PluckRawFirst, in order", first, err, 31)
			second, err := query.PluckRawFirst[cpItem, int64](ctx, both().OrderBy(query.Desc(score)).Offset(1), "score + 1")
			check("PluckRawFirst, offset", second, err, 11)
			// DISTINCT is that of the values, whichever arm they come from.
			twice := func() *query.SelectBuilder[cpItem] {
				return one(1).UnionAll(one(3)).UnionAll(one(1)).UnionAll(one(3)).Distinct()
			}
			scores, err = query.Pluck(ctx, twice().OrderBy(query.Desc(score)), score)
			check("Pluck, distinct", scores, err, []int64{30, 10})
			halves, err := query.PluckRaw[cpItem, int64](ctx, twice(), "score - score")
			check("PluckRaw, distinct", halves, err, []int64{0})
			scored, err := query.Into[cpItem, struct{ Score int64 }](ctx, twice().OrderBy(query.Asc(score)).Limit(1), query.Name("score"))
			check("Into, distinct", scored, err, []struct{ Score int64 }{{10}})
			if b.db.Dialect().Features().Has(dialect.FeatDistinctOn) {
				scores, err = query.Pluck(ctx, one(1).UnionAll(one(1)).UnionAll(one(2)).DistinctOn(id.Expr()).OrderBy(query.Asc(id)), score)
				check("Pluck, distinct on", scores, err, []int64{10, 20})
			}
			// An arm with a select list of its own goes with the one of the call.
			ids, err := query.Pluck(ctx, one(1).UnionAll(one(2).Project("score")), id)
			slices.Sort(ids)
			check("Pluck, a projected arm", ids, err, []int64{1, 20})
		})
	}
}

// TestDistinctCompound: Distinct on a set operation returns and counts each row of the whole of
// it once, in every way to read it.
func TestDistinctCompound(t *testing.T) {
	ctx := t.Context()
	id, score := query.Col[int64]("id"), query.Col[int64]("score")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cp_items")
			t.Cleanup(func() { dropTables(t, b.db, "cp_items") })
			execAll(t, b.db, "CREATE TABLE cp_items (id integer, score integer)", "INSERT INTO cp_items VALUES (1, 10), (1, 10), (2, 20), (3, 30)")
			feats := b.db.Dialect().Features()
			all := func() *query.SelectBuilder[cpItem] { return query.Select[cpItem](b.db) }
			upTo := func(n int64) *query.SelectBuilder[cpItem] { return all().Filter(id.Le(n)) }
			one, two, three := cpItem{1, 10}, cpItem{2, 20}, cpItem{3, 30}
			byID := func(q *query.SelectBuilder[cpItem]) *query.SelectBuilder[cpItem] { return q.OrderBy(query.Desc(id)) }
			type compound struct {
				name string
				q    func() *query.SelectBuilder[cpItem]
				want []cpItem
			}
			cases := []compound{
				{"union all", func() *query.SelectBuilder[cpItem] { return upTo(2).UnionAll(all()).Distinct() }, []cpItem{three, two, one}},
				{"distinct first", func() *query.SelectBuilder[cpItem] { return upTo(1).Distinct().UnionAll(upTo(2)).UnionAll(upTo(1)) }, []cpItem{two, one}},
				{"one arm's own", func() *query.SelectBuilder[cpItem] {
					return query.FromSubquery[cpItem](b.db, "d", upTo(1).Distinct()).UnionAll(upTo(1))
				}, []cpItem{one, one, one}},
				{"in a derived table", func() *query.SelectBuilder[cpItem] {
					return query.FromSubquery[cpItem](b.db, "d", upTo(1).UnionAll(upTo(2)).Distinct())
				}, []cpItem{two, one}},
				{"in a common table expression", func() *query.SelectBuilder[cpItem] {
					return all().WithCTE("d", upTo(1).UnionAll(upTo(2)).Distinct()).From("d")
				}, []cpItem{two, one}},
			}
			if feats.Has(dialect.FeatIntersectExcept) {
				cases = append(cases,
					compound{"except", func() *query.SelectBuilder[cpItem] { return all().UnionAll(all()).Except(upTo(1)).Distinct() }, []cpItem{three, two}},
					compound{"intersect", func() *query.SelectBuilder[cpItem] { return all().Intersect(upTo(2)).Distinct() }, []cpItem{two, one}})
			}
			if feats.Has(dialect.FeatDistinctOn) {
				cases = append(cases,
					compound{"except all", func() *query.SelectBuilder[cpItem] { return all().UnionAll(all()).ExceptAll(all()).Distinct() }, []cpItem{three, two, one}},
					compound{"distinct on", func() *query.SelectBuilder[cpItem] { return all().UnionAll(all()).DistinctOn(id.Expr()) }, []cpItem{three, two, one}})
			}
			for _, c := range cases {
				rows, err := byID(c.q()).All(ctx)
				if err != nil || !slices.Equal(rows, c.want) {
					t.Errorf("%s: All = %v, %v; want %v", c.name, rows, err, c.want)
				}
				if n, err := byID(c.q()).Count(ctx); err != nil || n != int64(len(c.want)) {
					t.Errorf("%s: Count = %d, %v; want %d", c.name, n, err, len(c.want))
				}
				second, err := byID(c.q()).Offset(1).First(ctx)
				if err != nil || second != c.want[1] {
					t.Errorf("%s: the second row = %v, %v; want %v", c.name, second, err, c.want[1])
				}
				if found, err := c.q().Exists(ctx); err != nil || !found {
					t.Errorf("%s: Exists = %v, %v", c.name, found, err)
				}
				var each []cpItem
				for r, err := range byID(c.q()).Iter(ctx) {
					if err != nil {
						t.Fatal(err)
					}
					each = append(each, r)
				}
				if !slices.Equal(each, c.want) {
					t.Errorf("%s: Iter = %v, want %v", c.name, each, c.want)
				}
			}
			// Select lists of the arms' own, and a condition.
			scores, err := query.Pluck(ctx, upTo(1).UnionAll(upTo(2).Project("score")).Distinct().OrderBy(query.Asc(score)), score)
			if err != nil || !slices.Equal(scores, []int64{10, 20}) {
				t.Errorf("Pluck with a projected arm = %v, %v; want [10 20]", scores, err)
			}
			n, err := all().Filter(id.InSubquery(upTo(1).Project("id").UnionAll(upTo(2).Project("id")).Distinct())).Count(ctx)
			if err != nil || n != 3 {
				t.Errorf("rows in the compound = %d, %v; want 3", n, err)
			}
		})
	}
}

// TestCompoundOrder: every set operator applies to the result of those before it, whichever
// the database would put first, also in a subquery.
func TestCompoundOrder(t *testing.T) {
	ctx := t.Context()
	id := query.Col[int64]("id")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatIntersectExcept) {
				t.Skip("no INTERSECT")
			}
			dropTables(t, b.db, "cp_items")
			t.Cleanup(func() { dropTables(t, b.db, "cp_items") })
			execAll(t, b.db, "CREATE TABLE cp_items (id integer, score integer)", "INSERT INTO cp_items VALUES (1, 1), (2, 2), (3, 3), (4, 4)")
			in := func(ids ...int64) *query.SelectBuilder[cpItem] {
				return query.Select[cpItem](b.db).Project("id", "score").Filter(id.In(ids...))
			}
			for name, c := range map[string]struct {
				q    func() *query.SelectBuilder[cpItem]
				want []int64
			}{
				"union, intersect":  {func() *query.SelectBuilder[cpItem] { return in(1).Union(in(2)).Intersect(in(2, 3)) }, []int64{2}},
				"except, intersect": {func() *query.SelectBuilder[cpItem] { return in(1, 2, 3).Except(in(2)).Intersect(in(3)) }, []int64{3}},
				"two of them": {func() *query.SelectBuilder[cpItem] {
					return in(1).Union(in(2)).Intersect(in(2)).Union(in(3)).Intersect(in(3, 4))
				}, []int64{3}},
				"intersect, union":          {func() *query.SelectBuilder[cpItem] { return in(1, 2).Intersect(in(2)).Union(in(4)) }, []int64{2, 4}},
				"union, intersect distinct": {func() *query.SelectBuilder[cpItem] { return in(1, 2).UnionAll(in(2)).Intersect(in(2, 3)).Distinct() }, []int64{2}},
			} {
				read := func(how string, q *query.SelectBuilder[cpItem]) {
					rows, err := q.OrderBy(query.Asc(id)).All(ctx)
					var ids []int64
					for _, r := range rows {
						ids = append(ids, r.ID)
					}
					if err != nil || !slices.Equal(ids, c.want) {
						t.Errorf("%s%s: %v, %v; want %v", name, how, ids, err, c.want)
					}
				}
				all := func() *query.SelectBuilder[cpItem] { return query.Select[cpItem](b.db) }
				read("", c.q())
				read(", limited", c.q().Limit(5))
				read(", a derived table", query.FromSubquery[cpItem](b.db, "d", c.q()))
				read(", a common table expression", all().WithCTE("d", c.q()).From("d"))
				read(", a condition", all().Filter(query.Exists(query.FromSubquery[cpItem](b.db, "d", c.q()).Project("1").Where("d.id = cp_items.id"))))
				if n, err := c.q().Count(ctx); err != nil || n != int64(len(c.want)) {
					t.Errorf("%s: Count = %d, %v; want %d", name, n, err, len(c.want))
				}
				if found, err := c.q().Exists(ctx); err != nil || !found {
					t.Errorf("%s: Exists = %v, %v", name, found, err)
				}
			}
			key := func(ids ...int64) *query.SelectBuilder[cpItem] {
				return query.Select[cpItem](b.db).Project("id").Filter(id.In(ids...))
			}
			keys := key(1).Union(key(2)).Intersect(key(2, 3))
			got, err := query.Pluck(ctx, query.Select[cpItem](b.db).Filter(id.InSubquery(keys)), id)
			if err != nil || !slices.Equal(got, []int64{2}) {
				t.Errorf("InSubquery = %v, %v; want [2]", got, err)
			}
			got, err = query.Pluck(ctx, query.Select[cpItem](b.db).Filter(id.NotInSubquery(keys)).OrderBy(query.Asc(id)), id)
			if err != nil || !slices.Equal(got, []int64{1, 3, 4}) {
				t.Errorf("NotInSubquery = %v, %v; want [1 3 4]", got, err)
			}
		})
	}
}

// TestNestedCTE: a common table expression of a derived table, or of another common table
// expression, is part of the statement around it.
func TestNestedCTE(t *testing.T) {
	ctx := t.Context()
	id := query.Col[int64]("id")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cp_items")
			t.Cleanup(func() { dropTables(t, b.db, "cp_items") })
			execAll(t, b.db, "CREATE TABLE cp_items (id integer, score integer)", "INSERT INTO cp_items VALUES (1, 10), (2, 20), (3, 30)")
			all := func() *query.SelectBuilder[cpItem] { return query.Select[cpItem](b.db) }
			high := func() *query.SelectBuilder[cpItem] { return all().WithCTE("high", all().Filter(id.Ge(2))).From("high") }
			for what, q := range map[string]*query.SelectBuilder[cpItem]{
				"a derived table":           query.FromSubquery[cpItem](b.db, "d", high()),
				"a common table expression": all().WithCTE("outside", high()).From("outside"),
				"both":                      query.FromSubquery[cpItem](b.db, "d", all().WithCTE("outside", high()).From("outside")).WithCTE("more", all()),
			} {
				rows, err := q.Filter(id.Le(2)).All(ctx)
				if want := []cpItem{{2, 20}}; err != nil || !slices.Equal(rows, want) {
					t.Errorf("%s: %v, %v; want %v", what, rows, err, want)
				}
			}
		})
	}
}

// TestCompoundOfJoins: a set operation of queries that join the table with itself is sorted by
// its own columns.
func TestCompoundOfJoins(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "sc_runners")
			t.Cleanup(func() { dropTables(t, b.db, "sc_runners") })
			if err := orm.AutoMigrate[scRunner](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			runners := []scRunner{{1, 10, 2, 1}, {2, 40, 3, 1}, {3, 20, 4, 2}, {4, 30, 1, 2}}
			if err := query.NewRepo[scRunner](b.db).InsertMany(ctx, runners); err != nil {
				t.Fatal(err)
			}
			id, rank := query.Col[int64]("id"), query.Col[int64]("rank")
			arm := func(least int64) *query.SelectBuilder[scRunner] {
				return query.Select[scRunner](b.db).JoinAs(query.InnerJoin, "n", "sc_runners", "n.id = sc_runners.next_id").Filter(rank.Of("n").Ge(least))
			}
			rows, err := arm(40).UnionAll(arm(20)).OrderBy(query.Desc(rank), query.Asc(id)).All(ctx)
			var ids []int64
			for _, r := range rows {
				ids = append(ids, r.ID)
			}
			// The next of 1 has 40, of 2 20, of 3 30, and of 4 10.
			if want := []int64{2, 3, 1, 1}; err != nil || !slices.Equal(ids, want) {
				t.Errorf("%v, %v; want %v", ids, err, want)
			}
		})
	}
}
