package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rcOwner struct {
	ID    int64
	Name  string   `orm:"name,size:20"`
	Items []rcItem `orm:"fk:owner_id"`
	Marks []rcMark `orm:"polymorphic:Owner"`
	Tags  []rcTag  `orm:"m2m:rc_owner_tags,joinForeignKey:owner_id,joinReferences:tag_id"`
}

type rcItem struct {
	ID        int64
	OwnerID   int64      `orm:"owner_id"`
	Name      string     `orm:"name,size:20"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

type rcMark struct {
	ID        int64
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type,size:20"`
	Name      string `orm:"name,size:20"`
}

type rcTag struct {
	ID        int64
	Name      string     `orm:"name,size:20"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (rcOwner) TableName() string { return "rc_owners" }
func (rcItem) TableName() string  { return "rc_items" }
func (rcMark) TableName() string  { return "rc_marks" }
func (rcTag) TableName() string   { return "rc_tags" }

// String is the item's name and owner, with a minus when it is deleted.
func (i rcItem) String() string {
	s := fmt.Sprintf("%s%d", i.Name, i.OwnerID)
	if i.DeletedAt != nil {
		s += "-"
	}
	return s
}

// aOrB is a raw condition that must stay one next to another.
const aOrB = "rc_items.name = 'a' OR rc_items.name = 'b'"

// TestRawConditionWithOr: a raw condition with an OR is one condition, whatever it is
// joined with: the row of another owner and the deleted row are neither read nor written.
func TestRawConditionWithOr(t *testing.T) {
	ctx := context.Background()
	id, owner, name := query.Col[int64]("id"), query.Col[int64]("owner_id"), query.Col[string]("name")
	tables := []string{"rc_owner_tags", "rc_tags", "rc_marks", "rc_items", "rc_owners"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{rcOwner{}, rcItem{}, rcMark{}, rcTag{}}); err != nil {
				t.Fatal(err)
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			owners := []rcOwner{{Name: "one"}, {Name: "two"}}
			var one, two, itemC int64
			seed := func(t *testing.T) {
				t.Helper()
				execAll(t, db, "DELETE FROM rc_owner_tags", "DELETE FROM rc_tags", "DELETE FROM rc_marks", "DELETE FROM rc_items", "DELETE FROM rc_owners")
				for i := range owners {
					owners[i] = rcOwner{Name: owners[i].Name}
					must(orm.NewRepo[rcOwner](db).Create(ctx, &owners[i]))
				}
				one, two = owners[0].ID, owners[1].ID
				now := time.Now()
				for _, it := range []rcItem{
					{OwnerID: one, Name: "a"}, {OwnerID: one, Name: "b"}, {OwnerID: one, Name: "c"},
					{OwnerID: one, Name: "a", DeletedAt: &now}, {OwnerID: one, Name: "b", DeletedAt: &now},
					{OwnerID: two, Name: "a"}, {OwnerID: two, Name: "b"},
				} {
					must(orm.NewRepo[rcItem](db).Create(ctx, &it))
					if it.Name == "c" {
						itemC = it.ID
					}
				}
				for _, m := range []rcMark{
					{OwnerID: one, OwnerType: "rc_owners", Name: "a"}, {OwnerID: one, OwnerType: "other", Name: "a"},
					{OwnerID: one, OwnerType: "other", Name: "b"}, {OwnerID: two, OwnerType: "rc_owners", Name: "b"},
				} {
					must(orm.NewRepo[rcMark](db).Create(ctx, &m))
				}
				tags := []*rcTag{{Name: "a"}, {Name: "b", DeletedAt: &now}, {Name: "c"}}
				for _, g := range tags {
					must(orm.NewRepo[rcTag](db).Create(ctx, g))
				}
				link, err := orm.AssociationOf[rcOwner, rcTag](db, &owners[0], "Tags")
				must(err)
				must(link.Attach(ctx, tags...))
			}
			// named writes the names of the owners in place of their keys.
			named := func(s string) string {
				return strings.NewReplacer(fmt.Sprint(one), "1", fmt.Sprint(two), "2").Replace(s)
			}
			itemList := func(rows []rcItem) string {
				names := make([]string, len(rows))
				for i, it := range rows {
					names[i] = named(it.String())
				}
				slices.Sort(names)
				return strings.Join(names, " ")
			}
			list := func(rows []rcItem, err error) (string, error) { return itemList(rows), err }

			seed(t)
			items := orm.NewRepo[rcItem](db)
			mine := items.Filter(owner.Eq(one))
			load := func(field string, get func(rcOwner) []string, where string) func() (string, error) {
				return func() (string, error) {
					ps := []rcOwner{{ID: one}}
					opt := orm.LoadWhere(where)
					var err error
					switch field {
					case "Items":
						err = orm.Load[rcOwner, rcItem](ctx, db, ps, field, opt)
					case "Marks":
						err = orm.Load[rcOwner, rcMark](ctx, db, ps, field, opt)
					case "Tags":
						err = orm.Load[rcOwner, rcTag](ctx, db, ps, field, opt)
					}
					return strings.Join(get(ps[0]), " "), err
				}
			}
			itemsOf := func(o rcOwner) []string { return []string{itemList(o.Items)} }
			marksOf := func(o rcOwner) (out []string) {
				for _, m := range o.Marks {
					out = append(out, m.Name+":"+m.OwnerType)
				}
				return out
			}
			tagsOf := func(o rcOwner) (out []string) {
				for _, g := range o.Tags {
					out = append(out, g.Name)
				}
				return out
			}
			for _, tc := range []struct {
				name string
				read func() (string, error)
				want string
			}{
				{"Find", func() (string, error) { return list(items.Where(aOrB).Find(ctx)) }, "a1 a2 b1 b2"},
				{"Find with a filter", func() (string, error) { return list(mine.Where(aOrB).Find(ctx)) }, "a1 b1"},
				{"Find with a second Where", func() (string, error) { return list(items.Where(aOrB).Where("owner_id = ?", one).Find(ctx)) }, "a1 b1"},
				{"Find with a scope", func() (string, error) {
					return list(items.Where(aOrB).Scopes(func(q *query.SelectBuilder[rcItem]) *query.SelectBuilder[rcItem] {
						return q.Filter(owner.Eq(one))
					}).Find(ctx))
				}, "a1 b1"},
				{"Find of deleted rows", func() (string, error) { return list(items.OnlyDeleted().Where(aOrB).Find(ctx)) }, "a1- b1-"},
				{"Get", func() (string, error) {
					_, err := items.Where(aOrB).Get(ctx, itemC)
					if errors.Is(err, liteorm.ErrNoRows) {
						return "no row", nil
					}
					return "a row", err
				}, "no row"},
				{"GetMany", func() (string, error) { return list(items.Where(aOrB).GetMany(ctx, itemC)) }, ""},
				{"FindInBatches", func() (string, error) {
					var all []rcItem
					err := mine.Where(aOrB).FindInBatches(ctx, 1, func(batch []rcItem) error {
						if all = append(all, batch...); len(all) > 5 {
							return errors.New("it does not end")
						}
						return nil
					})
					return list(all, err)
				}, "a1 b1"},
				{"Count and Exists", func() (string, error) {
					n, err := mine.Where(aOrB).Count(ctx)
					must(err)
					ok, err := items.Filter(owner.Eq(-1)).Where(aOrB).Exists(ctx)
					return fmt.Sprint(n, ok), err
				}, "2 false"},
				{"Select", func() (string, error) {
					return list(query.Select[rcItem](db).Where(aOrB).Filter(owner.Eq(two)).All(ctx))
				}, "a2 b2"},
				{"Count", func() (string, error) {
					n, err := query.Select[rcItem](db).Where(aOrB).Filter(owner.Eq(two)).Count(ctx)
					return fmt.Sprint(n), err
				}, "2"},
				{"an arm of a union", func() (string, error) {
					sel := func(o int64, where string) *query.SelectBuilder[rcItem] {
						return query.Select[rcItem](db).Where(where).Filter(owner.Eq(o))
					}
					return list(sel(two, "name = 'a' OR name = 'x'").UnionAll(sel(two, "name = 'b' OR name = 'x'")).All(ctx))
				}, "a2 b2"},
				{"a subquery", func() (string, error) {
					sub := query.Select[rcItem](db).Project("id").Where(aOrB).Filter(owner.Eq(two))
					return list(query.Select[rcItem](db).Filter(id.InSubquery(sub)).All(ctx))
				}, "a2 b2"},
				{"a correlated subquery", func() (string, error) {
					has := query.Exists(query.Select[rcItem](db).Project("1").Where("rc_items.owner_id = rc_owners.id").Where("rc_items.name = 'x' OR rc_items.name = 'c'"))
					names, err := query.Pluck(ctx, query.Select[rcOwner](db).Filter(has), name)
					return strings.Join(names, " "), err
				}, "one"},
				{"Having", func() (string, error) {
					keys, err := query.Pluck(ctx, query.Select[rcItem](db).GroupBy(owner.Expr()).
						Having("count(*) = ? OR count(*) = ?", 5, 2).Having("min(owner_id) = ?", two), owner)
					return named(strings.Trim(fmt.Sprint(keys), "[]")), err
				}, "2"},
				{"Load of has-many", load("Items", itemsOf, aOrB), "a1 b1"},
				{"Load of a polymorphic relation", load("Marks", marksOf, "name = 'a' OR name = 'b'"), "a:rc_owners"},
				{"Load of many-to-many", load("Tags", tagsOf, "rc_tags.name = 'a' OR rc_tags.name = 'b'"), "a"},
				{"LoadPath", func() (string, error) {
					ps := []rcOwner{{ID: one}}
					err := orm.LoadPath(ctx, db, ps, "Items", orm.LoadWhere(aOrB))
					return itemsOf(ps[0])[0], err
				}, "a1 b1"},
				{"Preloader", func() (string, error) {
					ps := []rcOwner{{ID: one}}
					err := orm.NewPreloader[rcOwner](db).With("Items", orm.LoadWhere("name = 'a' OR name = 'c'")).With("Items", orm.LoadWhere("name = 'c' OR name = 'b'")).Load(ctx, ps)
					return itemsOf(ps[0])[0], err
				}, "c1"},

				{"a comment at the end", func() (string, error) {
					return list(items.Where("name = ? -- the first", "a").Filter(owner.Eq(one)).Find(ctx))
				}, "a1"},
				{"a comment before a limit", func() (string, error) {
					return list(query.Select[rcItem](db).Where("name = 'c' OR owner_id < 0 -- one").Limit(0).All(ctx))
				}, ""},
				{"a comment in a join", func() (string, error) {
					return list(query.Select[rcItem](db).InnerJoin("rc_owners", "rc_owners.id = rc_items.owner_id -- its owner").Filter(owner.Of("rc_items").Eq(two)).All(ctx))
				}, "a2 b2"},
				{"a comment in the join of a subquery", func() (string, error) {
					sub := query.Select[rcOwner](db).Project("id")
					return list(query.Select[rcItem](db).JoinSubquery(query.InnerJoin, "o", sub, "o.id = rc_items.owner_id -- its owner").Filter(owner.Eq(two)).All(ctx))
				}, "a2 b2"},
				{"a comment in the order", func() (string, error) {
					return list(items.OrderBy(query.RawOrderTerm("id -- first")).Limit(1).Find(ctx))
				}, "a1"},
				{"a comment in the grouping", func() (string, error) {
					keys, err := query.Pluck(ctx, query.Select[rcItem](db).GroupBy(query.RawExpr("owner_id -- each")).Having("count(*) = 2"), owner)
					return named(strings.Trim(fmt.Sprint(keys), "[]")), err
				}, "2"},
			} {
				if got, err := tc.read(); err != nil || got != tc.want {
					t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
				}
			}

			// state is every item, deleted or not.
			const before = "a1 a1- a2 b1 b1- b2 c1"
			state := func() string {
				t.Helper()
				s, err := list(items.IncludeDeleted().Find(ctx))
				must(err)
				return s
			}
			live := query.Col[time.Time]("deleted_at").IsNull()
			toZ := func(q *query.UpdateBuilder[rcItem]) *query.UpdateBuilder[rcItem] { return q.Set(name.To("z")) }
			returned := func(rows []rcItem, err error) (int64, error) { return int64(len(rows)), err }
			type write struct {
				name  string
				needs dialect.Feature
				run   func() (int64, error)
				n     int64
				want  string
			}
			const updated, deleted = "a1- a2 b1- b2 c1 z1 z1", "a1- a2 b1- b2 c1"
			writes := []write{
				{"Update", 0, func() (int64, error) {
					return toZ(query.Update[rcItem](db)).Where(aOrB).Filter(owner.Eq(one), live).Exec(ctx)
				}, 2, updated},
				{"Update that returns", 0, func() (int64, error) {
					return returned(toZ(query.Update[rcItem](db)).Where(aOrB).Filter(owner.Eq(one), live).Returning(ctx))
				}, 2, updated},
				{"Update from another table", dialect.FeatUpdateFrom, func() (int64, error) {
					return toZ(query.Update[rcItem](db)).From("rc_owners").Where("rc_owners.id = rc_items.owner_id").Where(aOrB).
						Where("rc_owners.name = ?", "one").Where("rc_items.deleted_at IS NULL").Exec(ctx)
				}, 2, updated},
				{"Update with a comment", 0, func() (int64, error) {
					return query.Update[rcItem](db).Set(name.ToRaw("'z' -- new")).Where(aOrB+" -- old").Filter(owner.Eq(one), live).Exec(ctx)
				}, 2, updated},
				{"Delete", 0, func() (int64, error) {
					return query.Delete[rcItem](db).Where(aOrB).Filter(owner.Eq(one), live).Exec(ctx)
				}, 2, deleted},
				{"Delete that returns", 0, func() (int64, error) {
					return returned(query.Delete[rcItem](db).Where(aOrB).Filter(owner.Eq(one), live).Returning(ctx))
				}, 2, deleted},
				{"Delete with a correlated subquery", 0, func() (int64, error) {
					ofOne := query.Exists(query.Select[rcOwner](db).Project("1").Where("rc_owners.id = rc_items.owner_id").Where("rc_owners.name = 'x' OR rc_owners.name = 'one'"))
					return query.Delete[rcItem](db).Where(aOrB).Filter(ofOne, live).Exec(ctx)
				}, 2, deleted},
				{"DeleteMatching", 0, func() (int64, error) { return mine.Where(aOrB).DeleteMatching(ctx) }, 2, "a1- a1- a2 b1- b1- b2 c1"},
				{"DeleteMatching without a filter", 0, func() (int64, error) {
					return items.Where(aOrB).DeleteMatching(ctx)
				}, 4, "a1- a1- a2- b1- b1- b2- c1"},
				{"DeleteMatching of every row", 0, func() (int64, error) { return items.Where("1 = 1").DeleteMatching(ctx) }, 5, "a1- a1- a2- b1- b1- b2- c1-"},
				{"DeleteMatching for good", 0, func() (int64, error) {
					return orm.NewRepo[rcMark](db).Where("name = 'a' OR name = 'b'").Filter(owner.Eq(one), query.Col[string]("owner_type").Eq("rc_owners")).DeleteMatching(ctx)
				}, 1, before},
				{"FirstOrCreate", 0, func() (int64, error) {
					created, err := items.Where(aOrB).FirstOrCreate(ctx, &rcItem{OwnerID: two, Name: "c"}, name.Eq("c"))
					if !created {
						return 0, err
					}
					return 1, err
				}, 1, "a1 a1- a2 b1 b1- b2 c1 c2"},
			}
			for _, w := range writes {
				d := db.Dialect()
				if strings.HasSuffix(w.name, "that returns") && !d.Features().Has(dialect.FeatReturning) && !d.Features().Has(dialect.FeatOutput) || !d.Features().Has(w.needs) {
					continue
				}
				seed(t)
				mine = items.Filter(owner.Eq(one))
				if n, err := w.run(); err != nil || n != w.n {
					t.Errorf("%s: %d rows, %v; want %d", w.name, n, err, w.n)
				}
				if got := state(); got != w.want {
					t.Errorf("%s left %q, want %q", w.name, got, w.want)
				}
			}

			// A raw condition without a condition in it is an error of the database, alone and
			// next to another.
			seed(t)
			for _, frag := range []string{"", " \n\t", "-- nothing", "/* nothing */"} {
				for _, preds := range [][]query.Predicate{nil, {owner.Eq(one)}} {
					if n, err := query.Delete[rcItem](db).Where(frag).Filter(preds...).Exec(ctx); err == nil {
						t.Errorf("Delete where %q and %d filters: %d rows, no error", frag, len(preds), n)
					}
					if rows, err := query.Select[rcItem](db).Where(frag).Filter(preds...).Limit(1).All(ctx); err == nil {
						t.Errorf("Select where %q and %d filters: %d rows, no error", frag, len(preds), len(rows))
					}
				}
			}
			if got := state(); got != before {
				t.Errorf("the conditions without a condition left %q, want %q", got, before)
			}
			if _, err := query.Delete[rcItem](db).Where("name NOT IN ?", []string{}).Exec(ctx); !errors.Is(err, query.ErrUnfilteredWrite) {
				t.Errorf("Delete where a name is not in an empty list: %v, want ErrUnfilteredWrite", err)
			}
		})
	}
}

// rcCode is unique among its live rows of two kinds.
type rcCode struct {
	ID        int64
	Code      string     `gorm:"size:20;uniqueIndex:ux_rc_code,where:kind = 'a' OR kind = 'b'"`
	Kind      string     `gorm:"size:20"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (rcCode) TableName() string { return "rc_codes" }

// TestIndexPredicateWithOr: the predicate of a unique index is one condition next to the
// scope of the live rows, and the index is no difference afterward.
func TestIndexPredicateWithOr(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendSQLite && b.id != conformance.BackendPostgres {
			continue // the predicate of an index has no OR on SQL Server, and MySQL has none
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "rc_codes")
			t.Cleanup(func() { dropTables(t, b.db, "rc_codes") })
			if err := orm.AutoMigrate[rcCode](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[rcCode](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff after AutoMigrate = %+v, %v; want none", ch, err)
			}
			now := time.Now()
			codes := orm.NewRepo[rcCode](b.db)
			for _, kind := range []string{"a", "b", "c"} {
				for _, at := range []*time.Time{&now, nil, &now} {
					if err := codes.Create(ctx, &rcCode{Code: "code " + kind, Kind: kind, DeletedAt: at}); err != nil {
						t.Errorf("kind %s, deleted %v: %v", kind, at != nil, err)
					}
				}
				if err := codes.Create(ctx, &rcCode{Code: "code " + kind, Kind: kind}); (err == nil) != (kind == "c") {
					t.Errorf("a second live row of kind %s: %v", kind, err)
				}
			}
		})
	}
}
