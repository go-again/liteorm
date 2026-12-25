package conformance_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// dmNote is deleted softly, dmTag for good. Any hook that runs fails its write.
type dmNote struct {
	ID        int64
	Kind      string     `orm:"kind,size:20"`
	Rank      int        `orm:"rnk"`
	Updated   time.Time  `orm:"updated,autoupdatetime"`
	Millis    int64      `orm:"millis,autoupdatetime:milli"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

type dmTag struct {
	ID   int64
	Kind string `orm:"kind,size:20"`
	Rank int    `orm:"rnk"`
}

func (dmNote) TableName() string { return "dm_notes" }
func (dmTag) TableName() string  { return "dm_tags" }

var errDmHook = errors.New("hook ran")

func (*dmNote) BeforeDelete(context.Context, *orm.Event[dmNote]) error { return errDmHook }
func (*dmNote) AfterDelete(context.Context, *orm.Event[dmNote]) error  { return errDmHook }
func (*dmNote) BeforeUpdate(context.Context, *orm.Event[dmNote]) error { return errDmHook }
func (*dmTag) BeforeDelete(context.Context, *orm.Event[dmTag]) error   { return errDmHook }

// TestDeleteMatching: the rows that match the conditions of a view are deleted, softly
// with the stamps of Delete when the model has a soft-delete column, else for good.
func TestDeleteMatching(t *testing.T) {
	ctx := context.Background()
	kind, rank := query.Col[string]("kind"), query.Col[int]("rnk")
	first := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"dm_notes", "dm_tags"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			now := first
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrateAll(ctx, db, []any{dmNote{}, dmTag{}}); err != nil {
				t.Fatal(err)
			}
			seed := func(t *testing.T) (*orm.Repo[dmNote], *orm.Repo[dmTag]) {
				t.Helper()
				execAll(t, b.db, "DELETE FROM dm_notes", "DELETE FROM dm_tags")
				now = first
				notes, tags := orm.NewRepo[dmNote](db), orm.NewRepo[dmTag](db)
				for i, k := range []string{"a", "a", "b", "c"} {
					if err := notes.Create(ctx, &dmNote{Kind: k, Rank: i}); err != nil {
						t.Fatal(err)
					}
					if err := tags.Create(ctx, &dmTag{Kind: k, Rank: i}); err != nil {
						t.Fatal(err)
					}
				}
				return notes, tags
			}
			// state is the ranks of the notes that are live, and of the tags.
			state := func(t *testing.T) (live, tagRanks []int) {
				t.Helper()
				ns, err := orm.NewRepo[dmNote](db).OrderBy(query.Asc(rank)).Find(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range ns {
					live = append(live, n.Rank)
				}
				ts, err := orm.NewRepo[dmTag](db).OrderBy(query.Asc(rank)).Find(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, g := range ts {
					tagRanks = append(tagRanks, g.Rank)
				}
				return live, tagRanks
			}

			t.Run("soft", func(t *testing.T) {
				notes, _ := seed(t)
				now = first.Add(time.Hour)
				if n, err := notes.Filter(kind.Eq("a")).Where("dm_notes.rnk > ?", 0).DeleteMatching(ctx); err != nil || n != 1 {
					t.Fatalf("%d rows, %v; want 1", n, err)
				}
				// The row deleted before is no match now, and keeps its times.
				now = first.Add(2 * time.Hour)
				rankBelow := func(max int) orm.Scope[dmNote] {
					return func(q *query.SelectBuilder[dmNote]) *query.SelectBuilder[dmNote] { return q.Filter(rank.Lt(max)) }
				}
				if n, err := notes.Scopes(rankBelow(3)).DeleteMatching(ctx); err != nil || n != 2 {
					t.Fatalf("%d rows, %v; want 2", n, err)
				}
				rows, err := notes.IncludeDeleted().OrderBy(query.Asc(rank)).Find(ctx)
				if err != nil || len(rows) != 4 {
					t.Fatalf("%d rows left, %v; want all 4", len(rows), err)
				}
				for i, hours := range []int{2, 1, 2, 0} {
					at, r := first.Add(time.Duration(hours)*time.Hour), rows[i]
					if !r.Updated.Equal(at) || r.Millis != at.UnixMilli() || (r.DeletedAt == nil) != (hours == 0) || r.DeletedAt != nil && !r.DeletedAt.Equal(at) {
						t.Errorf("row %d = %+v, want it changed at %v", i, r, at)
					}
				}
				if n, err := notes.Filter(kind.Eq("a")).DeleteMatching(ctx); err != nil || n != 0 {
					t.Errorf("without a live match: %d rows, %v; want 0", n, err)
				}
			})

			t.Run("for good", func(t *testing.T) {
				_, tags := seed(t)
				if n, err := tags.Filter(kind.In("a", "b"), rank.InQuery(query.Select[dmNote](db).Project("rnk").Filter(rank.Gt(0)))).DeleteMatching(ctx); err != nil || n != 2 {
					t.Fatalf("%d rows, %v; want 2", n, err)
				}
				if _, left := state(t); !slices.Equal(left, []int{0, 3}) {
					t.Errorf("tags %v left, want 0 and 3", left)
				}
			})

			t.Run("on purpose", func(t *testing.T) {
				notes, tags := seed(t)
				if n, err := notes.Where("1 = 1").DeleteMatching(ctx); err != nil || n != 4 {
					t.Errorf("notes: %d rows, %v; want 4", n, err)
				}
				if n, err := tags.Where("1 = 1").DeleteMatching(ctx); err != nil || n != 4 {
					t.Errorf("tags: %d rows, %v; want 4", n, err)
				}
			})

			t.Run("in a transaction", func(t *testing.T) {
				seed(t)
				fail := errors.New("undo")
				err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					if _, err := orm.NewRepo[dmNote](tx).Filter(kind.Eq("a")).DeleteMatching(ctx); err != nil {
						return err
					}
					if _, err := orm.NewRepo[dmTag](tx).Filter(kind.Eq("a")).DeleteMatching(ctx); err != nil {
						return err
					}
					return fail
				})
				if live, tags := state(t); err != fail || len(live) != 4 || len(tags) != 4 {
					t.Errorf("after a rollback: %v, notes %v, tags %v; want all of them", err, live, tags)
				}
			})

			t.Run("refused", func(t *testing.T) {
				notes, tags := seed(t)
				a := notes.Filter(kind.Eq("a"))
				scope := func(f orm.Scope[dmNote]) *orm.Repo[dmNote] { return a.Scopes(f) }
				type q = *query.SelectBuilder[dmNote]
				for name, r := range map[string]*orm.Repo[dmNote]{
					"unfiltered":       notes,
					"empty filter":     notes.Filter(),
					"empty And":        notes.Filter(query.And()),
					"NOT IN none":      notes.Filter(kind.NotIn()),
					"raw NOT IN none":  notes.Where("kind NOT IN ?", []string{}),
					"an order":         a.OrderBy(query.Asc(rank)),
					"a limit":          a.Limit(1),
					"an offset":        a.Offset(1),
					"Select":           a.Select("deleted_at"),
					"Select or Omit":   a.Omit("updated"),
					"IncludeDeleted":   a.IncludeDeleted(),
					"OnlyDeleted":      a.OnlyDeleted(),
					"a join":           scope(func(b q) q { return b.CrossJoin("dm_tags") }),
					"a grouping":       scope(func(b q) q { return b.GroupBy(rank.Expr()) }),
					"a DISTINCT":       scope(func(b q) q { return b.Distinct() }),
					"a projection":     scope(func(b q) q { return b.Project("id") }),
					"a compound query": scope(func(b q) q { return b.Union(query.Select[dmNote](db)) }),
					"another source":   scope(func(b q) q { return b.From("dm_tags") }),
					"a row lock":       scope(func(b q) q { return b.ForUpdate() }),
					"unknown column":   notes.Filter(query.Col[int]("nope").Eq(1)),
				} {
					n, err := r.DeleteMatching(ctx)
					if err == nil || n != 0 {
						t.Errorf("%s: %d rows, %v; want an error", name, n, err)
						continue
					}
					unfiltered := slices.Contains([]string{"unfiltered", "empty filter", "empty And", "NOT IN none", "raw NOT IN none"}, name)
					if errors.Is(err, query.ErrUnfilteredWrite) != unfiltered {
						t.Errorf("%s: %v; ErrUnfilteredWrite wanted: %v", name, err, unfiltered)
					}
					if (strings.HasPrefix(name, "a ") || strings.HasPrefix(name, "an")) && !strings.Contains(err.Error(), "not "+name) {
						t.Errorf("%s: %v doesn't name the clause", name, err)
					}
				}
				if _, err := tags.DeleteMatching(ctx); !errors.Is(err, query.ErrUnfilteredWrite) {
					t.Errorf("a model without soft delete, unfiltered: %v", err)
				}
				if live, tagRanks := state(t); len(live) != 4 || len(tagRanks) != 4 {
					t.Errorf("a refused call deleted rows: notes %v, tags %v left", live, tagRanks)
				}
			})
		})
	}
}
