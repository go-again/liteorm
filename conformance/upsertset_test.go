package conformance_test

import (
	"context"
	"database/sql"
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

type usHour struct {
	ID        int64  `gorm:"primaryKey"`
	Day       string `gorm:"size:10;uniqueIndex:ux_us_hour"`
	Page      int64  `gorm:"uniqueIndex:ux_us_hour"`
	Hits      int64
	Last      int64 // the hits before the last change
	Seen      time.Time
	Updates   *int64 `gorm:"<-:update"`
	CreatedBy string `gorm:"<-:create"`
}

func (usHour) TableName() string { return "us_hours" }

func (h usHour) String() string {
	return fmt.Sprintf("%s/%d hits=%d last=%d by=%s", h.Day, h.Page, h.Hits, h.Last, h.CreatedBy)
}

// usUpserts returns the four upserts of both front-ends, each of all of vs.
func usUpserts[T any](sess liteorm.Session) map[string]func(ctx context.Context, vs []T, oc query.OnConflictSpec) error {
	each := func(upsert func(context.Context, *T, query.OnConflictSpec) error) func(context.Context, []T, query.OnConflictSpec) error {
		return func(ctx context.Context, vs []T, oc query.OnConflictSpec) error {
			for i := range vs {
				if err := upsert(ctx, &vs[i], oc); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return map[string]func(context.Context, []T, query.OnConflictSpec) error{
		"query one":  each(query.NewRepo[T](sess).Upsert),
		"query many": query.NewRepo[T](sess).UpsertMany,
		"orm one":    each(orm.NewRepo[T](sess).Upsert),
		"orm many": func(ctx context.Context, vs []T, oc query.OnConflictSpec) error {
			ps := make([]*T, len(vs))
			for i := range vs {
				ps[i] = &vs[i]
			}
			return orm.NewRepo[T](sess).UpsertInBatches(ctx, ps, oc, 2)
		},
	}
}

func usHours(t *testing.T, sess liteorm.Session) []string {
	t.Helper()
	rows, err := query.Select[usHour](sess).OrderBy(query.Asc(query.Col[string]("day")), query.Asc(query.Col[int64]("page"))).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.String()
	}
	return out
}

// TestUpsertSet: on a conflict the assignments of an upsert change the existing row
// from its own values and the proposed ones, alike on every backend, one row at a time
// and in batches, and whatever the order of the assignments.
func TestUpsertSet(t *testing.T) {
	ctx := context.Background()
	hits, last, page := query.Col[int64]("hits"), query.Col[int64]("last"), query.Col[int64]("page")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS us_hours") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[usHour](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for name, upsert := range usUpserts[usHour](b.db) {
				t.Run(name, func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM us_hours")
					on := query.OnConflict("day", "page")
					row := func(day string, page, hits int64, by string) usHour {
						return usHour{Day: day, Page: page, Hits: hits, Seen: at, CreatedBy: by}
					}
					first := []usHour{row("d1", 1, 10, "a"), row("d1", 2, 20, "a"), row("d2", 1, 30, "a")}
					again := []usHour{row("d1", 1, 1, "b"), row("d1", 3, 3, "b"), row("d2", 1, 2, "b")}
					count := on.DoUpdate("seen").Set(
						hits.ToExpr("? + ?", hits, hits.Proposed()),
						last.ToExpr("?", hits),
						query.Col[int64]("updates").ToExpr("COALESCE(?, 0) + ?", query.Col[int64]("updates"), 1))
					for _, vs := range [][]usHour{first, again} {
						if err := upsert(ctx, vs, count); err != nil {
							t.Fatal(err)
						}
					}
					want := []string{"d1/1 hits=11 last=10 by=a", "d1/2 hits=20 last=0 by=a", "d1/3 hits=3 last=0 by=b", "d2/1 hits=32 last=30 by=a"}
					if got := usHours(t, b.db); !slices.Equal(got, want) {
						t.Errorf("after counting:\n got %q\nwant %q", got, want)
					}
					n, err := query.Select[usHour](b.db).Filter(query.Col[int64]("updates").Eq(1)).Count(ctx)
					if err != nil || n != 2 {
						t.Errorf("%d rows have their update counted, %v; want 2", n, err)
					}

					// Every other kind of assignment, with only the assigned columns written.
					if err := upsert(ctx, []usHour{row("d2", 1, 99, "c")}, on.Set(hits.Dec(2), last.To(7))); err != nil {
						t.Fatal(err)
					}
					// An expression with a list and arguments of its own, in a batch.
					keep := hits.ToExpr("CASE WHEN ? IN ? THEN ? ELSE ? END", page, []int64{2, 3}, hits, hits.Proposed())
					if err := upsert(ctx, []usHour{row("d1", 1, 5, "c"), row("d1", 2, 5, "c"), row("d1", 3, 5, "c")}, on.Set(keep)); err != nil {
						t.Fatal(err)
					}
					want = []string{"d1/1 hits=5 last=10 by=a", "d1/2 hits=20 last=0 by=a", "d1/3 hits=3 last=0 by=b", "d2/1 hits=30 last=7 by=a"}
					if got := usHours(t, b.db); !slices.Equal(got, want) {
						t.Errorf("after assigning:\n got %q\nwant %q", got, want)
					}

					// DoNothing keeps the rows that exist and adds the others.
					if err := upsert(ctx, []usHour{row("d1", 1, 77, "d"), row("d3", 1, 77, "d")}, on.DoNothing()); err != nil {
						t.Fatal(err)
					}
					want = append(want, "d3/1 hits=77 last=0 by=d")
					if got := usHours(t, b.db); !slices.Equal(got, want) {
						t.Errorf("after DoNothing:\n got %q\nwant %q", got, want)
					}

					for what, oc := range map[string]query.OnConflictSpec{
						"twice":    on.DoUpdate("hits").Set(hits.Inc(1)),
						"readonly": on.Set(query.Col[string]("created_by").To("x")),
						"key":      on.Set(query.Col[int64]("id").Inc(1)),
						"unknown":  on.Set(hits.ToExpr("?", query.Col[int64]("nope"))),
						"nothing":  on.DoNothing().Set(hits.Inc(1)),
					} {
						if err := upsert(ctx, []usHour{row("d1", 1, 1, "e")}, oc); err == nil {
							t.Errorf("%s: no error", what)
						}
					}
					if got := usHours(t, b.db); !slices.Equal(got, want) {
						t.Errorf("a refused upsert changed the rows:\n got %q\nwant %q", got, want)
					}
				})
			}
		})
	}
}

// TestUpdateSetColumnArguments: an UPDATE's expression reads the columns it is given
// as they were before the statement, on a database that runs the assignments one after
// another too; two that read each other are refused there and swap elsewhere.
func TestUpdateSetColumnArguments(t *testing.T) {
	ctx := context.Background()
	hits, last := query.Col[int64]("hits"), query.Col[int64]("last")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS us_hours") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[usHour](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[usHour](b.db).Insert(ctx, &usHour{Day: "d", Hits: 5, Last: 2, CreatedBy: "a"}); err != nil {
				t.Fatal(err)
			}
			set := func(a ...query.Assignment) error {
				_, err := query.Update[usHour](b.db).Set(a...).Where("1 = 1").Exec(ctx)
				return err
			}
			if err := set(hits.Inc(1), last.ToExpr("? * ?", hits, 10)); err != nil {
				t.Fatal(err)
			}
			if got := usHours(t, b.db); got[0] != "d/0 hits=6 last=50 by=a" {
				t.Errorf("%s", got[0])
			}
			err := set(hits.ToExpr("?", last), last.ToExpr("?", hits))
			want := "d/0 hits=50 last=6 by=a"
			if b.db.Dialect().Features().Has(dialect.FeatSequentialSet) {
				if !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("a swap: %v, want ErrUnsupported", err)
				}
				want = "d/0 hits=6 last=50 by=a"
			} else if err != nil {
				t.Error(err)
			}
			if got := usHours(t, b.db); got[0] != want {
				t.Errorf("after a swap: %s, want %s", got[0], want)
			}
		})
	}
}

type usTotal struct {
	ID   int64
	Key  int64   `orm:"k,unique"`
	Hits int64   `orm:"hits"`
	Name *string `orm:"name,notnull"`
}

func (usTotal) TableName() string { return "us_totals" }

// TestUpsertManyStatements: a bulk upsert of more rows than one statement takes is all
// or nothing.
func TestUpsertManyStatements(t *testing.T) {
	ctx := context.Background()
	const rows = 4000
	hits := query.Col[int64]("hits")
	count := query.OnConflict("k").Set(hits.ToExpr("? + ?", hits, hits.Proposed()))
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS us_totals") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[usTotal](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			name := "n"
			vs := make([]*usTotal, rows)
			for i := range vs {
				vs[i] = &usTotal{Key: int64(i), Hits: 1, Name: &name}
			}
			var want int64
			for _, f := range []struct {
				name   string
				upsert func() error
			}{
				{"query", func() error {
					all := make([]usTotal, rows)
					for i, v := range vs {
						all[i] = *v
					}
					return query.NewRepo[usTotal](b.db).UpsertMany(ctx, all, count)
				}},
				{"orm", func() error { return orm.NewRepo[usTotal](b.db).UpsertInBatches(ctx, vs, count, 0) }},
			} {
				check := func() {
					t.Helper()
					if got, err := query.Sum(ctx, query.Select[usTotal](b.db), hits); err != nil || got != want {
						t.Errorf("%s: the hits add up to %d, %v; want %d", f.name, got, err, want)
					}
				}
				if err := f.upsert(); err != nil {
					t.Fatalf("%s: %v", f.name, err)
				}
				want += rows
				check()
				last := vs[rows-1]
				vs[rows-1] = &usTotal{Key: -1, Hits: 1}
				if err := f.upsert(); err == nil {
					t.Errorf("%s: a NULL in a NOT NULL column was stored", f.name)
				}
				vs[rows-1] = last
				check()
			}
		})
	}
}

// TestUpsertManySameRowTwice: two rows of one bulk upsert with the same conflict values
// are applied in turn on SQLite, MySQL and MariaDB. Postgres refuses to update a row
// twice, and SQL Server to insert or update it twice.
func TestUpsertManySameRowTwice(t *testing.T) {
	ctx := context.Background()
	name := "n"
	hits := query.Col[int64]("hits")
	twice := []usTotal{{Key: 1, Hits: 1, Name: &name}, {Key: 1, Hits: 2, Name: &name}}
	count := query.OnConflict("k").Set(hits.ToExpr("? + ?", hits, hits.Proposed()))
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS us_totals") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[usTotal](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[usTotal](b.db)
			merge := b.db.Dialect().Features().Has(dialect.FeatMerge)
			inTurn := !merge && b.id != conformance.BackendPostgres
			for _, c := range []struct {
				name  string
				oc    query.OnConflictSpec
				found bool // the row is there already
				ok    bool
				want  int64
			}{
				{"count a new row", count, false, inTurn, 3},
				{"count a stored row", count, true, inTurn, 13},
				{"skip a new row", count.DoNothing(), false, !merge, 1},
				{"skip a stored row", count.DoNothing(), true, true, 10},
			} {
				execAll(t, b.db, "DELETE FROM us_totals")
				if c.found {
					if err := repo.Insert(ctx, &usTotal{Key: 1, Hits: 10, Name: &name}); err != nil {
						t.Fatal(err)
					}
				}
				if err := repo.UpsertMany(ctx, twice, c.oc); (err == nil) != c.ok {
					t.Errorf("%s: %v, want success %v", c.name, err, c.ok)
				}
				if !c.ok {
					continue
				}
				if got, err := query.Sum(ctx, query.Select[usTotal](b.db), hits); err != nil || got != c.want {
					t.Errorf("%s: %d hits, %v; want %d", c.name, got, err, c.want)
				}
			}
		})
	}
}

type usKeyed struct {
	ID        int64  `gorm:"primaryKey"`
	Name      string `gorm:"size:40;uniqueIndex"`
	N         int64
	Code      string       `gorm:"size:40;default:UPPER('ab')"`
	DeletedAt sql.NullTime `gorm:"softDelete"`
	hooked    []string
}

func (usKeyed) TableName() string { return "us_keyed" }

func (k *usKeyed) BeforeSave(context.Context, *orm.Event[usKeyed]) error {
	k.hooked = append(k.hooked, "before")
	return nil
}

func (k *usKeyed) AfterCreate(context.Context, *orm.Event[usKeyed]) error {
	k.hooked = append(k.hooked, "after")
	return nil
}

// TestUpsertInBatchesModels: a batch upsert of models that differ in the columns they
// write, a set or an unset key and a default only the server knows, updates by the key
// or by a live row's unique column, and fires the create hooks of each element.
func TestUpsertInBatchesModels(t *testing.T) {
	ctx := context.Background()
	n := query.Col[int64]("n")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS us_keyed") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[usKeyed](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[usKeyed](b.db)
			stored := func() []string {
				t.Helper()
				rows, err := repo.IncludeDeleted().OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
				if err != nil {
					t.Fatal(err)
				}
				out := make([]string, len(rows))
				for i, r := range rows {
					out[i] = fmt.Sprintf("%d %s %d %s %v", r.ID, r.Name, r.N, r.Code, r.DeletedAt.Valid)
				}
				return out
			}
			add := func(target string) query.OnConflictSpec {
				return query.OnConflict(target).Set(n.ToExpr("? + ?", n, n.Proposed()))
			}
			if err := repo.UpsertInBatches(ctx, []*usKeyed{{ID: 50, Name: "a", N: 1, Code: "x"}, {ID: 51, Name: "b", N: 1}}, add("id"), 0); err != nil {
				t.Fatal(err)
			}
			vs := []*usKeyed{{ID: 50, Name: "a", N: 2}, {ID: 51, Name: "b", N: 2, Code: "y"}, {ID: 52, Name: "c", N: 2}}
			if err := repo.UpsertInBatches(ctx, vs, add("id"), 0); err != nil {
				t.Fatal(err)
			}
			want := []string{"50 a 3 x false", "51 b 3 AB false", "52 c 2 AB false"}
			if got := stored(); !slices.Equal(got, want) {
				t.Errorf("by key:\n got %q\nwant %q", got, want)
			}
			for _, v := range vs {
				if !slices.Equal(v.hooked, []string{"before", "after"}) {
					t.Errorf("hooks of %s: %q", v.Name, v.hooked)
				}
			}
			if !indexesLiveRows(b.db) {
				return // a soft-deleted row keeps its unique value
			}
			if err := repo.Delete(ctx, vs[1]); err != nil {
				t.Fatal(err)
			}
			if err := repo.UpsertInBatches(ctx, []*usKeyed{{Name: "a", N: 4}, {Name: "b", N: 4}}, add("name"), 0); err != nil {
				t.Fatal(err)
			}
			got := stored()
			for i, row := range got { // the database picks the key of the new row
				got[i] = strings.SplitN(row, " ", 2)[1]
			}
			slices.Sort(got)
			want = []string{"a 7 x false", "b 3 AB true", "b 4 AB false", "c 2 AB false"}
			if !slices.Equal(got, want) {
				t.Errorf("by a live row's name:\n got %q\nwant %q", got, want)
			}
		})
	}
}
