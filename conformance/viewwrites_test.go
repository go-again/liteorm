package conformance_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// vwNote is deleted softly, vwItem for good and by a composite key. Both record the
// hooks that run.
type vwNote struct {
	ID        int64      `orm:"id,pk,noauto"`
	Tenant    int        `orm:"tenant"`
	Title     string     `orm:"title,size:40"`
	Version   int        `orm:"version"`
	Token     txKey      `orm:"token,size:40,codec:text"`
	Due       time.Time  `orm:"due"`
	UpdatedAt time.Time  `orm:"updated_at,autoupdatetime"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
	Fired     []string   `orm:"-"`
}

type vwItem struct {
	Tenant int      `orm:"tenant,pk,noauto"`
	Code   string   `orm:"code,pk,size:20"`
	Title  string   `orm:"title,size:40"`
	Fired  []string `orm:"-"`
}

type vwTenant struct {
	ID     int  `orm:"id,pk,noauto"`
	Active bool `orm:"active"`
}

type vwSerial struct {
	ID     int64
	Tenant int `orm:"tenant"`
}

func (vwNote) TableName() string   { return "vw_notes" }
func (vwItem) TableName() string   { return "vw_items" }
func (vwTenant) TableName() string { return "vw_tenants" }
func (vwSerial) TableName() string { return "vw_serials" }

func (n *vwNote) fire(name string) error { n.Fired = append(n.Fired, name); return nil }
func (i *vwItem) fire(name string) error { i.Fired = append(i.Fired, name); return nil }

func (n *vwNote) BeforeCreate(context.Context, *orm.Event[vwNote]) error { return n.fire("before") }
func (n *vwNote) BeforeUpdate(context.Context, *orm.Event[vwNote]) error { return n.fire("before") }
func (n *vwNote) AfterUpdate(context.Context, *orm.Event[vwNote]) error  { return n.fire("after") }
func (n *vwNote) BeforeDelete(context.Context, *orm.Event[vwNote]) error { return n.fire("before") }
func (n *vwNote) AfterDelete(context.Context, *orm.Event[vwNote]) error  { return n.fire("after") }
func (i *vwItem) BeforeUpdate(context.Context, *orm.Event[vwItem]) error { return i.fire("before") }
func (i *vwItem) AfterUpdate(context.Context, *orm.Event[vwItem]) error  { return i.fire("after") }
func (i *vwItem) BeforeDelete(context.Context, *orm.Event[vwItem]) error { return i.fire("before") }
func (i *vwItem) AfterDelete(context.Context, *orm.Event[vwItem]) error  { return i.fire("after") }

// vwVerbs are the writes of one model by its key, those of a model without a soft-delete
// column without Restore.
func vwVerbs[T any](soft bool) map[string]func(context.Context, *orm.Repo[T], *T) error {
	verbs := map[string]func(context.Context, *orm.Repo[T], *T) error{
		"Update":  func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.Update(ctx, v) },
		"Updates": func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.Updates(ctx, v, "title") },
		"Updates of nothing named": func(ctx context.Context, r *orm.Repo[T], v *T) error {
			return r.Updates(ctx, v)
		},
		"Update without a column": func(ctx context.Context, r *orm.Repo[T], v *T) error {
			return r.Select("title").Omit("title").Update(ctx, v)
		},
		"Save":        func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.Save(ctx, v) },
		"Delete":      func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.Delete(ctx, v) },
		"ForceDelete": func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.ForceDelete(ctx, v) },
	}
	if soft {
		verbs["Restore"] = func(ctx context.Context, r *orm.Repo[T], v *T) error { return r.Restore(ctx, v) }
	}
	return verbs
}

var vwTables = []string{"vw_notes", "vw_items", "vw_tenants", "vw_serials"}

// vwSetup makes the tables on b and returns a handle whose clock is *now.
func vwSetup(t *testing.T, b liveDB, now *time.Time, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	dropTables(t, b.db, vwTables...)
	t.Cleanup(func() { dropTables(t, b.db, vwTables...) })
	opts = append(opts, liteorm.WithClock(func() time.Time { return *now }))
	db := liteorm.New(b.db.Querier(), b.db.Dialect(), opts...)
	if err := orm.AutoMigrateAll(context.Background(), db, []any{vwNote{}, vwItem{}, vwTenant{}, vwSerial{}}); err != nil {
		t.Fatal(err)
	}
	return db
}

// vwSeed stores the notes and items 1 and 2, of the tenants of the same number, of which
// only the first is active.
func vwSeed(t *testing.T, db *liteorm.DB, at time.Time) {
	t.Helper()
	ctx := context.Background()
	execAll(t, db, "DELETE FROM vw_notes", "DELETE FROM vw_items", "DELETE FROM vw_tenants")
	for i := 1; i <= 2; i++ {
		n := vwNote{ID: int64(i), Tenant: i, Title: "old", Version: 7, Token: txKey{"t"}, Due: at, UpdatedAt: at}
		if err := orm.NewRepo[vwNote](db).Create(ctx, &n); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[vwItem](db).Create(ctx, &vwItem{Tenant: i, Code: "x", Title: "old"}); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[vwTenant](db).Create(ctx, &vwTenant{ID: i, Active: i == 1}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestKeyedWritesStayInView: a write by key changes its row only when the row matches the
// conditions of the view, whatever form they have, and is ErrNoRows otherwise.
func TestKeyedWritesStayInView(t *testing.T) {
	ctx := context.Background()
	first := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	tenant := query.Col[int]("tenant")
	type nq = *query.SelectBuilder[vwNote]
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			now := first
			db := vwSetup(t, b, &now)
			quoted := string(db.Dialect().QuoteIdent(nil, "vw_notes")) + "." + string(db.Dialect().QuoteIdent(nil, "tenant"))
			notes, items := orm.NewRepo[vwNote](db), orm.NewRepo[vwItem](db)
			active := query.Select[vwTenant](db).Project("id").Filter(query.Col[bool]("active").Eq(true))
			// Each holds for the note of tenant 1 and not for that of tenant 2.
			views := map[string]*orm.Repo[vwNote]{
				"Where":       notes.Where("tenant = ?", 1),
				"Where OR":    notes.Where("tenant = ? OR tenant = ?", 1, 5),
				"Where list":  notes.Where("tenant IN ?", []int{1, 5}),
				"two Where":   notes.Where("title <> ?", "new").Where("tenant < ?", 2),
				"Filter":      notes.Filter(tenant.Eq(1), query.Col[string]("title").Eq("old")),
				"Scopes":      notes.Scopes(func(q nq) nq { return q.Filter(tenant.Lt(2)).Where("version = ?", 7) }),
				"encoded":     notes.Filter(tenant.Eq(1), query.Col[txKey]("token").Eq(txKey{"t"}), query.Col[time.Time]("due").Eq(first)),
				"qualified":   notes.Filter(tenant.Of("vw_notes").Eq(1)),
				"quoted":      notes.Where(quoted+" = ?", 1),
				"a subquery":  notes.Filter(tenant.InSubquery(active)),
				"raw query":   notes.Where("tenant IN (SELECT id FROM vw_tenants WHERE id = ?)", 1),
				"correlated":  notes.Filter(query.Exists(query.Select[vwItem](db).Project("1").Where("vw_items.tenant = vw_notes.tenant AND vw_items.tenant < ?", 2))),
				"always true": notes.Where("tenant = ?", 1).Where("1 = 1").Filter(query.And(), tenant.NotIn()).Where("tenant NOT IN ?", []int{}),
			}
			note := func(t *testing.T, id int64) vwNote {
				t.Helper()
				v, err := notes.IncludeDeleted().Get(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			for verb, write := range vwVerbs[vwNote](true) {
				t.Run(verb, func(t *testing.T) {
					for name, view := range views {
						now = first
						vwSeed(t, db, first)
						if verb == "Restore" {
							for id := range 2 {
								if err := notes.Delete(ctx, &vwNote{ID: int64(id + 1)}); err != nil {
									t.Fatal(err)
								}
							}
						}
						now = first.Add(time.Hour)
						before := note(t, 2)
						v := before
						v.Title = "new"
						if err := write(ctx, view, &v); !errors.Is(err, liteorm.ErrNoRows) {
							t.Errorf("%s, outside: %v, want ErrNoRows", name, err)
						}
						if after := note(t, 2); !reflect.DeepEqual(after, before) {
							t.Errorf("%s, outside: the row is %+v, was %+v", name, after, before)
						}
						if !slices.Equal(v.Fired, []string{"before"}) {
							t.Errorf("%s, outside: hooks %v ran", name, v.Fired)
						}
						// As with a key that no row has, v has its new times and its old
						// soft-delete field.
						gone := before
						gone.ID = 9
						if err := write(ctx, notes, &gone); verb != "Save" && !errors.Is(err, liteorm.ErrNoRows) {
							t.Errorf("%s, no row: %v, want ErrNoRows", name, err)
						}
						if !v.UpdatedAt.Equal(gone.UpdatedAt) || !reflect.DeepEqual(v.DeletedAt, before.DeletedAt) {
							t.Errorf("%s, outside: v holds %v and %v; with a wrong key %v and %v", name, v.UpdatedAt, v.DeletedAt, gone.UpdatedAt, gone.DeletedAt)
						}

						v = note(t, 1)
						v.Title = "new"
						if err := write(ctx, view, &v); err != nil {
							t.Errorf("%s, inside: %v", name, err)
						}
						if !slices.Equal(v.Fired, []string{"before", "after"}) {
							t.Errorf("%s, inside: hooks %v ran", name, v.Fired)
						}
						got, err := notes.IncludeDeleted().Filter(query.Col[int64]("id").Eq(1)).Find(ctx)
						if err != nil {
							t.Fatal(err)
						}
						var changed bool
						switch verb {
						case "ForceDelete":
							changed = len(got) == 0
						case "Delete":
							changed = len(got) == 1 && got[0].DeletedAt != nil && got[0].UpdatedAt.Equal(now)
						case "Restore":
							changed = len(got) == 1 && got[0].DeletedAt == nil && got[0].UpdatedAt.Equal(now)
						case "Update without a column":
							changed = len(got) == 1 && got[0].Title == "old"
						default:
							changed = len(got) == 1 && got[0].Title == "new"
						}
						if !changed {
							t.Errorf("%s, inside: the rows are %+v", name, got)
						}
					}
				})
			}

			for verb, write := range vwVerbs[vwItem](false) {
				t.Run("composite key/"+verb, func(t *testing.T) {
					vwSeed(t, db, first)
					view := items.Where("title = ? AND tenant IN (SELECT id FROM vw_tenants WHERE active = ?)", "old", true)
					if err := write(ctx, view, &vwItem{Tenant: 2, Code: "x", Title: "new"}); !errors.Is(err, liteorm.ErrNoRows) {
						t.Errorf("outside: %v, want ErrNoRows", err)
					}
					if err := write(ctx, view, &vwItem{Tenant: 1, Code: "x", Title: "old"}); err != nil {
						t.Errorf("inside, with the values the row has: %v", err)
					}
					left, err := items.OrderBy(query.Asc(tenant)).Find(ctx)
					want := []vwItem{{Tenant: 1, Code: "x", Title: "old"}, {Tenant: 2, Code: "x", Title: "old"}}
					if strings.HasSuffix(verb, "Delete") {
						want = want[1:]
					}
					if err != nil || !reflect.DeepEqual(left, want) {
						t.Errorf("rows %+v, %v; want %+v", left, err, want)
					}
				})
			}
		})
	}
}

// TestKeyedWriteScopes: the view's conditions add to its soft-delete scope, a write may
// change the column it depends on, and Save inserts only a row that isn't there.
func TestKeyedWriteScopes(t *testing.T) {
	ctx := context.Background()
	first := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			now := first
			db := vwSetup(t, b, &now)
			notes := orm.NewRepo[vwNote](db)
			mine := notes.Where("tenant = ?", 1)

			t.Run("version", func(t *testing.T) {
				vwSeed(t, db, first)
				read, err := notes.Get(ctx, int64(1))
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []error{nil, liteorm.ErrNoRows} { // the second copy is stale
					v := read
					v.Version++
					if err := notes.Where("version = ?", read.Version).Update(ctx, &v); !errors.Is(err, want) {
						t.Errorf("Update: %v, want %v", err, want)
					}
				}
				if v, err := notes.Get(ctx, int64(1)); err != nil || v.Version != 8 {
					t.Errorf("version %d, %v; want 8", v.Version, err)
				}
			})

			t.Run("deleted rows", func(t *testing.T) {
				vwSeed(t, db, first)
				for id := int64(1); id <= 2; id++ {
					if err := notes.Delete(ctx, &vwNote{ID: id}); err != nil {
						t.Fatal(err)
					}
				}
				for name, c := range map[string]struct {
					view *orm.Repo[vwNote]
					id   int64
					want error
				}{
					"live":                {mine, 1, liteorm.ErrNoRows},
					"included":            {mine.IncludeDeleted(), 1, nil},
					"only deleted":        {mine.OnlyDeleted(), 1, nil},
					"included, outside":   {mine.IncludeDeleted(), 2, liteorm.ErrNoRows},
					"only deleted, other": {mine.OnlyDeleted(), 2, liteorm.ErrNoRows},
				} {
					if err := c.view.Updates(ctx, &vwNote{ID: c.id, Title: "new"}, "title"); !errors.Is(err, c.want) {
						t.Errorf("Updates, %s: %v, want %v", name, err, c.want)
					}
				}
				// ForceDelete and Restore reach a deleted row, but not one of another tenant.
				for _, write := range []func(context.Context, *vwNote) error{mine.Restore, mine.ForceDelete} {
					if err := write(ctx, &vwNote{ID: 2}); !errors.Is(err, liteorm.ErrNoRows) {
						t.Errorf("outside: %v, want ErrNoRows", err)
					}
					if err := write(ctx, &vwNote{ID: 1}); err != nil {
						t.Errorf("inside: %v", err)
					}
				}
			})

			t.Run("Save", func(t *testing.T) {
				vwSeed(t, db, first)
				// A row that isn't there is inserted as it is, also when the view leaves it out.
				if err := mine.Save(ctx, &vwNote{ID: 3, Tenant: 3, Due: first}); err != nil {
					t.Fatal(err)
				}
				if err := mine.Save(ctx, &vwNote{ID: 3, Tenant: 1, Due: first}); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("the row of tenant 3: %v, want ErrNoRows", err)
				}
				// So is one whose key the database assigns.
				serials := orm.NewRepo[vwSerial](db)
				own, other := vwSerial{Tenant: 1}, vwSerial{Tenant: 2}
				for _, v := range []*vwSerial{&own, &other} {
					if err := serials.Where("tenant = ?", 1).Save(ctx, v); err != nil {
						t.Fatal(err)
					}
				}
				if err := serials.Where("tenant = ?", 1).Save(ctx, &own); err != nil {
					t.Errorf("inside: %v", err)
				}
				if err := serials.Where("tenant = ?", 1).Save(ctx, &other); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("outside: %v, want ErrNoRows", err)
				}
				if n, err := serials.Count(ctx); err != nil || n != 2 {
					t.Errorf("%d rows, %v; want 2", n, err)
				}
			})

			t.Run("no match", func(t *testing.T) {
				vwSeed(t, db, first)
				if err := notes.Filter(query.Col[int]("tenant").In()).Update(ctx, &vwNote{ID: 1}); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("in no tenant: %v, want ErrNoRows", err)
				}
			})
		})
	}
}

// TestKeyedWritesRefuseClauses: a write by key takes the conditions of its view and no
// other clause, and says so before a hook or a statement runs.
func TestKeyedWritesRefuseClauses(t *testing.T) {
	ctx := context.Background()
	type q = *query.SelectBuilder[vwNote]
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "vw.db"), log.options()...) {
		if b.id != conformance.BackendSQLite {
			continue // nothing reaches the database
		}
		now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
		db := vwSetup(t, b, &now, log.options()...)
		notes := orm.NewRepo[vwNote](db).Where("tenant = ?", 1)
		scope := func(f orm.Scope[vwNote]) *orm.Repo[vwNote] { return notes.Scopes(f) }
		views := map[string]*orm.Repo[vwNote]{
			"an order":         notes.OrderBy(query.Asc(query.Col[int]("version"))),
			"a limit":          notes.Limit(1),
			"an offset":        notes.Offset(1),
			"a join":           scope(func(b q) q { return b.CrossJoin("vw_tenants") }),
			"a grouping":       scope(func(b q) q { return b.GroupBy(query.Col[int]("tenant").Expr()) }),
			"a DISTINCT":       scope(func(b q) q { return b.Distinct() }),
			"a projection":     scope(func(b q) q { return b.Project("id") }),
			"a compound query": scope(func(b q) q { return b.Union(query.Select[vwNote](db)) }),
			"another source":   scope(func(b q) q { return b.From("vw_items") }),
			"a row lock":       scope(func(b q) q { return b.ForUpdate() }),
		}
		log.execs, log.query = nil, liteorm.QueryEvent{}
		for name, write := range vwVerbs[vwNote](true) {
			verb, _, _ := strings.Cut(name, " ")
			for clause, view := range views {
				for _, id := range []int64{0, 1} { // Save inserts the first
					v := vwNote{ID: id}
					err := write(ctx, view, &v)
					if err == nil || !strings.Contains(err.Error(), "query: "+verb+" on ") || !strings.Contains(err.Error(), "not "+clause) {
						t.Errorf("%s with %s: %v; want an error with both", name, clause, err)
					}
					if len(v.Fired) > 0 || !v.UpdatedAt.IsZero() {
						t.Errorf("%s with %s changed the model: %+v", name, clause, v)
					}
				}
			}
			v := vwNote{ID: 1}
			if err := write(ctx, notes.Filter(query.Col[int]("nope").Eq(1)), &v); err == nil || len(v.Fired) > 0 {
				t.Errorf("%s with an unknown column: %v, hooks %v", name, err, v.Fired)
			}
		}
		if len(log.execs) > 0 || log.query.SQL != "" {
			t.Errorf("a refused write ran %q and %q", log.execs, log.query.SQL)
		}
	}
}

// TestUpsertRefusesView: an upsert that can update a row is an error on a view with a
// clause that can leave rows out, before a hook or a statement runs. One that only inserts
// works there, and so does one on a view with an order, a limit or an offset alone.
func TestUpsertRefusesView(t *testing.T) {
	ctx := context.Background()
	type q = *query.SelectBuilder[vwNote]
	type repo = *orm.Repo[vwNote]
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "vw.db"), log.options()...) {
		t.Run(string(b.id), func(t *testing.T) {
			now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
			db := vwSetup(t, b, &now, log.options()...)
			vwSeed(t, db, now)
			notes := orm.NewRepo[vwNote](db)
			upserts := map[string]func(repo, *vwNote, query.OnConflictSpec) error{
				"Upsert": func(r repo, v *vwNote, oc query.OnConflictSpec) error { return r.Upsert(ctx, v, oc) },
				"UpsertInBatches": func(r repo, v *vwNote, oc query.OnConflictSpec) error {
					return r.UpsertInBatches(ctx, []*vwNote{v}, oc, 10)
				},
			}
			updating := []query.OnConflictSpec{
				query.OnConflict("id"), query.OnConflict("id").DoUpdate("title"),
				query.OnConflict("id").Set(query.Col[int]("version").Inc(1)),
			}
			views := map[string]repo{
				"Where":          notes.Where("tenant = ?", 1),
				"Filter":         notes.Filter(query.Col[int]("tenant").Eq(1)),
				"an empty list":  notes.Filter(query.Col[int]("tenant").NotIn()),
				"Scopes":         notes.Scopes(func(b q) q { return b.Where("tenant = ?", 1) }),
				"Where, OrderBy": notes.Where("tenant = ?", 1).OrderBy(query.Asc(query.Col[int]("version"))),
				"a join":         notes.Scopes(func(b q) q { return b.Join("vw_tenants", "vw_tenants.id = vw_notes.tenant") }),
				"a grouping":     notes.Scopes(func(b q) q { return b.GroupBy(query.Col[int]("tenant").Expr()) }),
				"a compound":     notes.Scopes(func(b q) q { return b.Union(query.Select[vwNote](db)) }),
				"another source": notes.Scopes(func(b q) q { return b.From("vw_items") }),
				"deleted rows":   notes.IncludeDeleted().Where("tenant = ?", 1),
			}
			for verb, upsert := range upserts {
				log.execs, log.query = nil, liteorm.QueryEvent{}
				for name, view := range views {
					for _, oc := range updating {
						v := vwNote{ID: 1, Tenant: 1, Title: "new"}
						err := upsert(view, &v, oc)
						if err == nil || !strings.HasPrefix(err.Error(), "orm: "+verb+" on ") || !strings.Contains(err.Error(), "use Save, or Create and Update") {
							t.Errorf("%s on a view with %s: %v; want it refused, by name", verb, name, err)
						}
						if len(v.Fired) > 0 || !v.UpdatedAt.IsZero() {
							t.Errorf("%s on a view with %s changed the model: %+v", verb, name, v)
						}
					}
				}
				if len(log.execs) > 0 || log.query.SQL != "" {
					t.Errorf("a refused %s ran %q and %q", verb, log.execs, log.query.SQL)
				}

				for i, view := range []repo{
					notes, notes.Filter(), notes.Scopes(func(b q) q { return b }), notes.Limit(1), notes.Offset(5), notes.IncludeDeleted(),
					notes.OrderBy(query.Asc(query.Col[int]("version"))).Limit(1),
				} {
					title := verb + string(rune('a'+i))
					if err := upsert(view, &vwNote{ID: 2, Tenant: 2, Title: title, Due: now}, query.OnConflict("id").DoUpdate("title")); err != nil {
						t.Fatalf("%s on view %d without a condition: %v", verb, i, err)
					}
					if got, err := notes.Get(ctx, 2); err != nil || got.Title != title {
						t.Errorf("%s on view %d without a condition stored %+v, %v; want %s", verb, i, got, err, title)
					}
				}

				// DoNothing inserts a row, whatever the view, and leaves one that is there.
				mine, id := notes.Where("tenant = ?", 1), int64(10+len(verb))
				for _, title := range []string{"first", "second"} {
					if err := upsert(mine, &vwNote{ID: id, Tenant: 2, Title: title, Due: now}, query.OnConflict("id").DoNothing()); err != nil {
						t.Errorf("%s with DoNothing: %v", verb, err)
					}
				}
				if got, err := notes.Get(ctx, id); err != nil || got.Title != "first" {
					t.Errorf("%s with DoNothing: %+v, %v; want the first title", verb, got, err)
				}
			}
			mine := notes.Where("tenant = ?", 1)
			if err := mine.UpsertInBatches(ctx, nil, query.OnConflict("id"), 10); err != nil {
				t.Errorf("UpsertInBatches of nothing: %v", err)
			}
			if created, err := mine.CreateIfAbsent(ctx, &vwNote{ID: 30, Tenant: 2, Due: now}, "id"); err != nil || !created {
				t.Errorf("CreateIfAbsent: %t, %v", created, err)
			}
			if err := mine.Create(ctx, &vwNote{ID: 31, Tenant: 2, Due: now}); err != nil {
				t.Errorf("Create: %v", err)
			}
			if err := mine.CreateInBatches(ctx, []*vwNote{{ID: 32, Tenant: 2, Due: now}}, 10); err != nil {
				t.Errorf("CreateInBatches: %v", err)
			}
		})
	}
}
