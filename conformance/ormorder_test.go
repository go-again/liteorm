package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type rankedItem struct {
	ID    int64 `orm:"id,pk,noauto"`
	Score *int64
}

func (rankedItem) TableName() string { return "ranked_items" }

// TestRepoOrderByNulls: a typed term of Repo.OrderBy places NULLs the same way
// on every backend, for every read that keeps the view's order; a raw term is
// emitted as written, and an unknown column is an error.
func TestRepoOrderByNulls(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ranked_items")
			t.Cleanup(func() { dropTables(t, b.db, "ranked_items") })
			if err := orm.AutoMigrate[rankedItem](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[rankedItem](b.db)
			for id, score := range map[int64]*int64{1: new(int64(20)), 2: nil, 3: new(int64(10)), 4: nil, 5: new(int64(30))} {
				if err := repo.Create(ctx, &rankedItem{ID: id, Score: score}); err != nil {
					t.Fatal(err)
				}
			}
			id, score := query.Col[int64]("id"), query.Col[int64]("score")
			for name, c := range map[string]struct {
				term query.OrderTerm
				want []int64
			}{
				"asc":              {query.Asc(score), []int64{2, 4, 3, 1, 5}},
				"desc":             {query.Desc(score), []int64{5, 1, 3, 2, 4}},
				"asc nulls last":   {query.Asc(score).NullsLast(), []int64{3, 1, 5, 2, 4}},
				"desc nulls first": {query.Desc(score).NullsFirst(), []int64{2, 4, 5, 1, 3}},
				"raw":              {query.RawOrderTerm("id * -1"), []int64{5, 4, 3, 2, 1}},
			} {
				view := repo.OrderBy(c.term, query.Asc(id))
				if name == "raw" {
					view = repo.OrderBy(c.term)
				}
				rows, err := view.Find(ctx)
				var got []int64
				for _, r := range rows {
					got = append(got, r.ID)
				}
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("%s: Find = %v, %v; want %v", name, got, err, c.want)
				}
				if first, err := view.First(ctx); err != nil || first.ID != c.want[0] {
					t.Errorf("%s: First = %d, %v; want %d", name, first.ID, err, c.want[0])
				}
				var init rankedItem
				if found, err := view.FirstOrInit(ctx, &init); err != nil || !found || init.ID != c.want[0] {
					t.Errorf("%s: FirstOrInit = %d, %v, %v; want %d", name, init.ID, found, err, c.want[0])
				}
			}
			if _, err := repo.OrderBy(query.Asc(query.Col[int64]("scroe"))).Find(ctx); err == nil || !strings.Contains(err.Error(), "scroe") {
				t.Errorf("OrderBy on an unknown column = %v, want an error naming it", err)
			}
		})
	}
}
