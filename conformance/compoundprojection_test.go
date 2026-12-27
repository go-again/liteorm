package conformance_test

import (
	"fmt"
	"slices"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/query"
)

type cpItem struct {
	ID    int64 `orm:"id,pk,noauto"`
	Score int64
}

func (cpItem) TableName() string { return "cp_items" }

// TestProjectedCompound: Into, Pluck and PluckExpr read their expressions of the rows of the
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
			highest, err := query.PluckExprFirst[cpItem, int64](ctx, both(), "MAX(score)")
			check("PluckExprFirst", highest, err, 30)
			// DISTINCT is that of the values, whichever arm they come from.
			twice := func() *query.SelectBuilder[cpItem] {
				return one(1).UnionAll(one(3)).UnionAll(one(1)).UnionAll(one(3)).Distinct()
			}
			scores, err = query.Pluck(ctx, twice().OrderBy(query.Desc(score)), score)
			check("Pluck, distinct", scores, err, []int64{30, 10})
			halves, err := query.PluckExpr[cpItem, int64](ctx, twice(), "score - score")
			check("PluckExpr, distinct", halves, err, []int64{0})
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
