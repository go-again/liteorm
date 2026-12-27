package conformance_test

import (
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

type prfItem struct {
	ID    int64 `orm:"id,pk,noauto"`
	Score int64 `orm:"score"`
}

func (prfItem) TableName() string { return "prf_items" }

// TestPluckRawFirst: PluckRawFirst reads the first row alone, in the order of the query, and
// says when there is none, on every backend.
func TestPluckRawFirst(t *testing.T) {
	ctx := t.Context()
	id, score := query.Col[int64]("id"), query.Col[int64]("score")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "prf_items")
			t.Cleanup(func() { dropTables(t, b.db, "prf_items") })
			execAll(t, b.db, "CREATE TABLE prf_items (id integer, score integer)", "INSERT INTO prf_items VALUES (1, 10), (2, 20), (3, 30)")
			for _, tc := range []struct {
				name, expr string
				q          *query.SelectBuilder[prfItem]
				want       int64
			}{
				{"ordered", "score * 2", query.Select[prfItem](b.db).OrderBy(query.Desc(score)), 60},
				{"offset", "score * 2", query.Select[prfItem](b.db).OrderBy(query.Desc(score)).Offset(1), 40},
				{"under a larger limit", "score * 2", query.Select[prfItem](b.db).OrderBy(query.Asc(score)).Limit(2), 20},
				{"no order", "score * 2", query.Select[prfItem](b.db).Filter(id.Eq(2)), 40},
				{"aggregate", "MAX(score)", query.Select[prfItem](b.db), 30},
				{"aggregate of no row", "COUNT(*)", query.Select[prfItem](b.db).Filter(id.Eq(9)), 0},
				{"grouped", "COUNT(*)", query.Select[prfItem](b.db).GroupBy(score.Expr()), 1},
			} {
				got, err := query.PluckRawFirst[prfItem, int64](ctx, tc.q, tc.expr)
				if err != nil || got != tc.want {
					t.Errorf("%s: %d, %v; want %d", tc.name, got, err, tc.want)
				}
			}
			if _, err := query.PluckRawFirst[prfItem, int64](ctx, query.Select[prfItem](b.db).Filter(id.Eq(9)), "score"); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("no row: %v, want ErrNoRows", err)
			}
		})
	}
}
