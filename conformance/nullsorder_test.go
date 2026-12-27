package conformance_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rankedRow struct {
	ID    int64
	Grp   int64
	Score *int64
}

func (rankedRow) TableName() string { return "ranked_rows" }

// TestTypedOrderNullsAllBackends: typed ORDER BY terms place NULLs the same way
// on every backend, by default and with NullsFirst and NullsLast, in a query, in
// a window and with DISTINCT ON's leading order.
func TestTypedOrderNullsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db,
				"DROP TABLE IF EXISTS ranked_rows",
				"CREATE TABLE ranked_rows (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL, score INTEGER)",
				"INSERT INTO ranked_rows (id, grp, score) VALUES (1, 1, 20), (2, 1, NULL), (3, 2, 10), (4, 2, NULL), (5, 2, 30)",
			)
			t.Cleanup(func() { _, _ = b.db.Exec(ctx, "DROP TABLE IF EXISTS ranked_rows") })

			id, score := query.Col[int64]("id"), query.Col[int64]("score")
			for name, c := range map[string]struct {
				term query.OrderTerm
				want []int64
			}{
				"asc":              {query.Asc(score), []int64{2, 4, 3, 1, 5}},
				"desc":             {query.Desc(score), []int64{5, 1, 3, 2, 4}},
				"asc nulls first":  {query.Asc(score).NullsFirst(), []int64{2, 4, 3, 1, 5}},
				"asc nulls last":   {query.Asc(score).NullsLast(), []int64{3, 1, 5, 2, 4}},
				"desc nulls first": {query.Desc(score).NullsFirst(), []int64{2, 4, 5, 1, 3}},
				"desc nulls last":  {query.Desc(score).NullsLast(), []int64{5, 1, 3, 2, 4}},
			} {
				got, err := query.Pluck(ctx, query.Select[rankedRow](b.db).OrderBy(c.term, query.Asc(id)), id)
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("%s = %v, %v; want %v", name, got, err, c.want)
				}

				type numbered struct {
					ID int64
					N  int64
				}
				rows, err := query.Into[rankedRow, numbered](ctx, query.Select[rankedRow](b.db).OrderBy(query.RawOrderTerm("n")),
					id.Expr(), query.RowNumber().Over(query.NewWindow().OrderBy(c.term, query.Asc(id)), "n"))
				var windowed []int64
				for _, r := range rows {
					windowed = append(windowed, r.ID)
				}
				if err != nil || !slices.Equal(windowed, c.want) {
					t.Errorf("window %s = %v, %v; want %v", name, windowed, err, c.want)
				}
			}

			if !b.db.Dialect().Features().Has(dialect.FeatDistinctOn) {
				return
			}
			grp := query.Col[int64]("grp")
			rows, err := query.Select[rankedRow](b.db).DistinctOn(grp.Expr()).OrderBy(query.Asc(grp), query.Desc(score)).All(ctx)
			if err != nil || len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 5 {
				t.Errorf("DISTINCT ON grp by score desc = %+v, %v; want ids 1 and 5", rows, err)
			}
		})
	}
}

// plainRanked reads the same rows into a field that has no NULL.
type plainRanked struct {
	ID    int64
	Grp   int64 `orm:"grp,notnull"`
	Score int64
}

func (plainRanked) TableName() string { return "ranked_rows" }

// TestPlacedNullsOfPlainField: a term that places NULLs does so whatever the field can hold,
// and an item of the select list that has the name of a column sorts as itself.
func TestPlacedNullsOfPlainField(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ranked.db"), liteorm.WithNullAsZero(true)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ranked_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ranked_rows") })
			execAll(t, b.db,
				"CREATE TABLE ranked_rows (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL, score INTEGER)",
				"INSERT INTO ranked_rows (id, grp, score) VALUES (1, 1, 20), (2, 2, NULL), (3, 3, 10), (4, 4, NULL), (5, 5, 30)",
			)
			type item struct {
				ID  int64
				Grp *int64
			}
			id, grp, score := query.Col[int64]("id"), query.Col[int64]("grp"), query.Col[int64]("score")
			sel := func() *query.SelectBuilder[plainRanked] { return query.Select[plainRanked](b.db) }
			for name, c := range map[string]struct {
				order func(query.Column[int64]) query.OrderTerm
				byDef bool // the placement is the default one
				want  []int64
			}{
				"asc":              {query.Asc[int64], true, []int64{2, 4, 3, 1, 5}},
				"desc":             {query.Desc[int64], true, []int64{5, 1, 3, 2, 4}},
				"asc nulls first":  {func(c query.Column[int64]) query.OrderTerm { return query.Asc(c).NullsFirst() }, false, []int64{2, 4, 3, 1, 5}},
				"asc nulls last":   {func(c query.Column[int64]) query.OrderTerm { return query.Asc(c).NullsLast() }, false, []int64{3, 1, 5, 2, 4}},
				"desc nulls first": {func(c query.Column[int64]) query.OrderTerm { return query.Desc(c).NullsFirst() }, false, []int64{2, 4, 5, 1, 3}},
				"desc nulls last":  {func(c query.Column[int64]) query.OrderTerm { return query.Desc(c).NullsLast() }, false, []int64{5, 1, 3, 2, 4}},
			} {
				check := func(what string, got []int64, err error) {
					t.Helper()
					if err != nil || !slices.Equal(got, c.want) {
						t.Errorf("%s, %s = %v, %v; want %v", what, name, got, err, c.want)
					}
				}
				items, err := query.Into[plainRanked, item](ctx, sel().OrderBy(c.order(grp), query.Asc(id)), id.Expr(), query.RawExpr("score AS grp"))
				var got []int64
				for _, r := range items {
					got = append(got, r.ID)
				}
				check("an item", got, err)
				total := query.Col[int64]("total").Unvalidated()
				sums, err := query.Into[plainRanked, struct{ ID, Total *int64 }](ctx, sel().GroupBy(id.Expr()).OrderBy(c.order(total), query.Asc(id)), id.Expr(), query.SumAs(score, "total"))
				got = nil
				for _, r := range sums {
					got = append(got, *r.ID)
				}
				check("a sum", got, err)
				if c.byDef {
					continue // Postgres keeps its own order for a field that has no NULL
				}
				got, err = query.Pluck(ctx, sel().OrderBy(c.order(score), query.Asc(id)), id)
				check("Pluck", got, err)
				rows, err := orm.NewRepo[plainRanked](b.db).OrderBy(c.order(score), query.Asc(id)).Find(ctx)
				got = nil
				for _, r := range rows {
					got = append(got, r.ID)
				}
				check("Find", got, err)
			}
		})
	}
}
