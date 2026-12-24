package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type laItem struct {
	ID     int64
	BoxID  int64
	Name   *string
	Data   []byte
	Weight float64
	At     *time.Time
}

func (laItem) TableName() string { return "la_items" }

type laBox struct {
	ID    int64
	Items []laItem `orm:"fk:box_id"`
}

func (laBox) TableName() string { return "la_boxes" }

// TestListAfterIn: a slice bound after IN or NOT IN in a raw fragment compares
// with its elements, whatever the type of the column, and an empty one with
// nothing: IN is false and NOT IN true, for a NULL too.
func TestListAfterIn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "la_items", "la_boxes")
			t.Cleanup(func() { dropTables(t, b.db, "la_items", "la_boxes") })
			if err := orm.AutoMigrate[laBox](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[laItem](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			boxes, items := orm.NewRepo[laBox](b.db), orm.NewRepo[laItem](b.db)
			box := laBox{}
			if err := boxes.Create(ctx, &box); err != nil {
				t.Fatal(err)
			}
			at := func(day int) time.Time { return time.Date(2024, 3, day, 10, 0, 0, 0, time.UTC) }
			for i, name := range []string{"a", "b", "c"} {
				it := laItem{BoxID: box.ID, Name: &name, Data: []byte{byte(i), 0xff}, Weight: float64(i) + 0.5, At: new(at(i + 1))}
				if err := items.Create(ctx, &it); err != nil {
					t.Fatal(err)
				}
			}
			if err := items.Create(ctx, &laItem{BoxID: box.ID, Weight: 9}); err != nil { // 4: the rest NULL
				t.Fatal(err)
			}

			got := func(frag string, args ...any) []int64 {
				t.Helper()
				ids, err := query.Pluck(ctx, query.Select[laItem](b.db).Where(frag, args...).OrderBy(query.Asc(query.Col[int64]("id"))), query.Col[int64]("id"))
				if err != nil {
					t.Errorf("%s %v: %v", frag, args, err)
				}
				return ids
			}
			for _, c := range []struct {
				col   string
				list  any
				in    []int64
				notIn []int64
			}{
				{"id", []int64{1, 3, 77}, []int64{1, 3}, []int64{2, 4}},
				{"id", []any{1}, []int64{1}, []int64{2, 3, 4}},
				{"name", []string{"a", "c"}, []int64{1, 3}, []int64{2}},
				{"data", [][]byte{{1, 0xff}}, []int64{2}, []int64{1, 3}},
				{"weight", [2]float64{0.5, 9}, []int64{1, 4}, []int64{2, 3}},
				{"at", []time.Time{at(2), at(3)}, []int64{2, 3}, []int64{1}},
				{"id", []int64{}, nil, []int64{1, 2, 3, 4}},
				{"name", []string(nil), nil, []int64{1, 2, 3, 4}},
				{"name", []any{}, nil, []int64{1, 2, 3, 4}},
				{"data", [][]byte{}, nil, []int64{1, 2, 3, 4}},
				{"weight", []float64{}, nil, []int64{1, 2, 3, 4}},
				{"at", []time.Time{}, nil, []int64{1, 2, 3, 4}},
			} {
				col := string(b.db.Dialect().QuoteIdent(nil, c.col))
				for frag, want := range map[string][]int64{
					col + " IN ?":            c.in,
					col + " in (?)":          c.in,
					col + " NOT IN ?":        c.notIn,
					"NOT " + col + " IN (?)": c.notIn,
				} {
					if ids := got(frag+" AND box_id = ?", c.list, box.ID); !slices.Equal(ids, want) {
						t.Errorf("%s %v = %v, want %v", frag, c.list, ids, want)
					}
				}
			}

			// A long list stays within what each backend takes in one statement.
			long := make([]int64, 2000)
			for i := range long {
				long[i] = int64(i) + 3
			}
			if ids := got("id IN ? AND box_id = ?", long, box.ID); !slices.Equal(ids, []int64{3, 4}) {
				t.Errorf("a long list = %v", ids)
			}
			// SQL Server has no row values.
			if b.id != conformance.BackendMSSQL {
				if ids := got("(id, name) IN ?", [][]any{{1, "a"}, {2, "x"}, {3, "c"}}); !slices.Equal(ids, []int64{1, 3}) {
					t.Errorf("rows = %v", ids)
				}
				for frag, want := range map[string][]int64{
					"(id, name) IN ?":             nil,
					"(id, name) NOT IN (?)":       {1, 2, 3, 4},
					"NOT (id, name, weight) IN ?": {1, 2, 3, 4},
				} {
					for _, empty := range []any{[][]any{}, [][2]string(nil)} {
						if ids := got(frag+" AND box_id = ?", empty, box.ID); !slices.Equal(ids, want) {
							t.Errorf("%s of no rows = %v, want %v", frag, ids, want)
						}
					}
				}
				if _, err := query.Delete[laItem](b.db).Where("(id, name) NOT IN ?", [][]any{}).Exec(ctx); !errors.Is(err, query.ErrUnfilteredWrite) {
					t.Errorf("a delete of all rows: %v", err)
				}
			}
			if b.db.Dialect().Features().Has(dialect.FeatArray) {
				if ids := got("id = ANY(?) AND id IN ?", []int64{1, 2, 3}, []int64{2, 3, 4}); !slices.Equal(ids, []int64{2, 3}) {
					t.Errorf("an array = %v", ids)
				}
			}

			listAfterInElsewhere(t, b.db, box)
		})
	}
}

// listAfterInElsewhere binds lists in the fragments that are no Where of a query:
// four items are in the box, 1 to 4.
func listAfterInElsewhere(t *testing.T, db *liteorm.DB, box laBox) {
	ctx := context.Background()
	items := orm.NewRepo[laItem](db)
	if n, err := items.Where("id IN ?", []int64{1, 2, 9}).Count(ctx); err != nil || n != 2 {
		t.Errorf("Repo.Where: %d, %v", n, err)
	}
	owners := []laBox{box}
	if err := orm.Load[laBox, laItem](ctx, db, owners, "Items", orm.LoadWhere("id NOT IN ?", []int64{1, 2, 3})); err != nil || len(owners[0].Items) != 1 {
		t.Errorf("LoadWhere: %d items, %v", len(owners[0].Items), err)
	}
	ids, err := query.RawWithMarkers[int64](ctx, db, "SELECT id FROM la_items WHERE id IN ? AND box_id = ? ORDER BY id", []int64{2, 3}, box.ID)
	if err != nil || !slices.Equal(ids, []int64{2, 3}) {
		t.Errorf("RawWithMarkers: %v, %v", ids, err)
	}
	n, err := query.Update[laItem](db).
		Set(query.Col[float64]("weight").ToExpr("CASE WHEN id IN ? THEN weight + ? ELSE 0 END", []int64{1, 2}, 100)).
		Where("id NOT IN (?)", []int64{4}).Exec(ctx)
	if err != nil || n != 3 {
		t.Errorf("Update: %d, %v", n, err)
	}
	if n, err := items.Where("weight IN ?", []float64{100.5, 101.5, 0, 9}).Count(ctx); err != nil || n != 4 {
		t.Errorf("after the update: %d, %v", n, err)
	}
	if n, err := query.Delete[laItem](db).Where("id IN ?", []int64{}).Exec(ctx); err != nil || n != 0 {
		t.Errorf("Delete of an empty list: %d, %v", n, err)
	}
	if _, err := query.Delete[laItem](db).Where("id NOT IN ?", []int64{}).Exec(ctx); !errors.Is(err, query.ErrUnfilteredWrite) {
		t.Errorf("Delete of all but an empty list: %v", err)
	}
	if n, err := query.Delete[laItem](db).Where("id NOT IN ? AND box_id = ?", []int64{}, box.ID).Exec(ctx); err != nil || n != 4 {
		t.Errorf("Delete in the box: %d, %v", n, err)
	}
	if _, err := query.ExecWithMarkers(ctx, db, "DELETE FROM la_boxes WHERE id IN (?)", []int64{box.ID}); err != nil {
		t.Errorf("ExecWithMarkers: %v", err)
	}
	if n, err := orm.NewRepo[laBox](db).Count(ctx); err != nil || n != 0 {
		t.Errorf("boxes left: %d, %v", n, err)
	}
}
