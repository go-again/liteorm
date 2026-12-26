package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ctTicket has a number that the database counts up beside a key that the caller assigns.
type ctTicket struct {
	Ref   string `orm:"ref,pk,size:20"`
	No    int64  `orm:"no,autoincrement,notnull"`
	Title string `orm:"title,size:20"`
	seen  []string
}

func (c *ctTicket) BeforeUpdate(_ context.Context, ev *orm.Event[ctTicket]) error {
	if c.Title == "hook" {
		c.No = 640
	}
	c.seen = slices.Clone(ev.Columns)
	return nil
}

func (c *ctTicket) AfterUpdate(_ context.Context, ev *orm.Event[ctTicket]) error {
	c.seen = append(slices.Clone(c.seen), "|")
	c.seen = append(c.seen, ev.Columns...)
	return nil
}

func ctRows(t *testing.T, sess liteorm.Session) []string {
	t.Helper()
	rows, err := orm.NewRepo[ctTicket](sess).OrderBy(query.Asc(query.Col[string]("ref"))).Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %d %s", r.Ref, r.No, r.Title))
	}
	return out
}

// TestCounterOutsideKey: an insert stores the value of an autoincrement column that isn't the
// key when the field is set. Otherwise the database generates it, and the field gets it.
// SQLite can't, so there an unset value is an error and nothing is stored.
func TestCounterOutsideKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db, generates := b.db, gpGenerates(b.db)
			dropTables(t, db, "ct_ticket")
			t.Cleanup(func() { dropTables(t, db, "ct_ticket") })
			for range 2 {
				if err := orm.AutoMigrate[ctTicket](ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			if ch, err := orm.Diff[ctTicket](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff = %+v, %v; want none", ch, err)
			}
			repo, explicit := orm.NewRepo[ctTicket](db), query.NewRepo[ctTicket](db)
			clear := func() { execAll(t, db, "DELETE FROM ct_ticket") }
			stored := func(ok bool, err error) error {
				if err == nil && !ok {
					err = errors.New("nothing stored")
				}
				return err
			}
			for name, insert := range map[string]func(*ctTicket) error{
				"orm.Create":              func(v *ctTicket) error { return repo.Create(ctx, v) },
				"orm.Save":                func(v *ctTicket) error { return repo.Save(ctx, v) },
				"orm.Upsert":              func(v *ctTicket) error { return repo.Upsert(ctx, v, query.OnConflict("ref")) },
				"orm.CreateIfAbsent":      func(v *ctTicket) error { return stored(repo.CreateIfAbsent(ctx, v, "ref")) },
				"orm.CreateWithRelations": func(v *ctTicket) error { return repo.CreateWithRelations(ctx, v) },
				"orm.CreateInBatches":     func(v *ctTicket) error { return repo.CreateInBatches(ctx, []*ctTicket{v}, 0) },
				"query.Insert":            func(v *ctTicket) error { return explicit.Insert(ctx, v) },
				"query.InsertIfAbsent":    func(v *ctTicket) error { return stored(explicit.InsertIfAbsent(ctx, v, "ref")) },
				"query.Upsert":            func(v *ctTicket) error { return explicit.Upsert(ctx, v, query.OnConflict("ref")) },
			} {
				clear()
				set := ctTicket{Ref: "a", No: 7000, Title: "set"}
				if err := insert(&set); err != nil || set.No != 7000 {
					t.Errorf("%s of a set number: %v, %d", name, err, set.No)
				}
				unset := ctTicket{Ref: "b"}
				err := insert(&unset)
				if !generates {
					if err == nil || !strings.Contains(err.Error(), "field No of ctTicket is not set") {
						t.Errorf("%s without a number: %v; want an error that names the field", name, err)
					}
					if got := ctRows(t, db); !slices.Equal(got, []string{"a 7000 set"}) {
						t.Errorf("%s without a number stored %q", name, got)
					}
					continue
				}
				got := ctRows(t, db)
				if err != nil || len(got) != 2 || got[0] != "a 7000 set" || got[1] == "b 0 " {
					t.Errorf("%s without a number: %v, stored %q", name, err, got)
					continue
				}
				readBack := db.Dialect().Features().Has(dialect.FeatReturning) || db.Dialect().Features().Has(dialect.FeatOutput) ||
					name != "orm.CreateInBatches" && name != "query.Upsert"
				if want := fmt.Sprintf("b %d ", unset.No); readBack && got[1] != want {
					t.Errorf("%s stored %q and left %d in the struct", name, got[1], unset.No)
				}
			}

			batch := func() []*ctTicket {
				return []*ctTicket{{Ref: "a"}, {Ref: "b"}, {Ref: "c", No: 9000}, {Ref: "d", No: 9100}, {Ref: "e"}}
			}
			values := func(vs []*ctTicket) (out []ctTicket) {
				for _, v := range vs {
					out = append(out, *v)
				}
				return out
			}
			for name, insert := range map[string]func([]*ctTicket) error{
				"orm.CreateInBatches": func(vs []*ctTicket) error { return repo.CreateInBatches(ctx, vs, 0) },
				"orm.UpsertInBatches": func(vs []*ctTicket) error { return repo.UpsertInBatches(ctx, vs, query.OnConflict("ref"), 0) },
				"query.InsertMany":    func(vs []*ctTicket) error { return explicit.InsertMany(ctx, values(vs)) },
				"query.UpsertMany":    func(vs []*ctTicket) error { return explicit.UpsertMany(ctx, values(vs), query.OnConflict("ref")) },
			} {
				clear()
				vs := batch()
				err := insert(vs)
				if !generates {
					if err == nil || !strings.Contains(err.Error(), "field No of ctTicket is not set") || len(ctRows(t, db)) > 0 {
						t.Errorf("%s: %v, stored %q; want an error and no row", name, err, ctRows(t, db))
					}
					vs = vs[2:4]
					err = insert(vs)
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				rows, err := repo.OrderBy(query.Asc(query.Col[string]("ref"))).Find(ctx)
				if err != nil || len(rows) != len(vs) {
					t.Errorf("%s stored %+v, %v", name, rows, err)
					continue
				}
				seen := map[int64]bool{}
				for i, r := range rows {
					if r.Ref != vs[i].Ref || r.No == 0 || seen[r.No] || vs[i].No != 0 && vs[i].No != r.No {
						t.Errorf("%s: row %+v for %+v", name, r, *vs[i])
					}
					if name == "orm.CreateInBatches" && vs[i].No == 0 && !db.Dialect().Features().Has(dialect.FeatOnDuplicateKey) {
						t.Errorf("%s: %q got no number", name, r.Ref)
					}
					seen[r.No] = true
				}
			}
		})
	}
}

// TestUpdateCounterOutsideKey: an update of a whole model writes an autoincrement column that
// is set, but not a 0 for one that isn't, and leaves it alone on SQL Server, which refuses to
// change it. One that the caller names is written as it is.
func TestUpdateCounterOutsideKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db, fixed := b.db, b.db.Dialect().Features().Has(dialect.FeatIdentityInsert)
			dropTables(t, db, "ct_ticket")
			t.Cleanup(func() { dropTables(t, db, "ct_ticket") })
			if err := orm.AutoMigrate[ctTicket](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo, explicit := orm.NewRepo[ctTicket](db), query.NewRepo[ctTicket](db)
			named := func(vs ...string) []string { return vs }
			for _, tc := range []struct {
				name  string
				write func(v *ctTicket) error
				no    int64
				title string
				want  int64
				cols  []string // of the hooks' events
			}{
				{"orm.Update", func(v *ctTicket) error { return repo.Update(ctx, v) }, 6, "x", 6, named("no", "title", "|", "no", "title")},
				{"orm.Update, unset", func(v *ctTicket) error { return repo.Update(ctx, v) }, 0, "x", 5, named("title", "|", "title")},
				{"orm.Update, set by a hook", func(v *ctTicket) error { return repo.Update(ctx, v) }, 0, "hook", 640, named("title", "|", "no", "title")},
				{"orm.Save", func(v *ctTicket) error { return repo.Save(ctx, v) }, 6, "x", 6, named("no", "title", "|", "no", "title")},
				{"orm.Save, unset", func(v *ctTicket) error { return repo.Save(ctx, v) }, 0, "x", 5, named("title", "|", "title")},
				{"orm.Updates of the title", func(v *ctTicket) error { return repo.Updates(ctx, v, "title") }, 6, "x", 5, named("title", "|", "title")},
				{"orm.Upsert", func(v *ctTicket) error { return repo.Upsert(ctx, v, query.OnConflict("ref")) }, 6, "x", 6, nil},
				{"orm.UpsertInBatches", func(v *ctTicket) error {
					return repo.UpsertInBatches(ctx, []*ctTicket{v}, query.OnConflict("ref"), 0)
				}, 6, "x", 6, nil},
				{"query.Update", func(v *ctTicket) error { return explicit.Update(ctx, v) }, 6, "x", 6, nil},
				{"query.Update, unset", func(v *ctTicket) error { return explicit.Update(ctx, v) }, 0, "x", 5, nil},
				{"query.Upsert", func(v *ctTicket) error { return explicit.Upsert(ctx, v, query.OnConflict("ref")) }, 6, "x", 6, nil},
				{"query.UpsertMany", func(v *ctTicket) error {
					return explicit.UpsertMany(ctx, []ctTicket{*v}, query.OnConflict("ref"))
				}, 6, "x", 6, nil},
			} {
				execAll(t, db, "DELETE FROM ct_ticket")
				if err := repo.Create(ctx, &ctTicket{Ref: "a", No: 5, Title: "old"}); err != nil {
					t.Fatal(err)
				}
				v := ctTicket{Ref: "a", No: tc.no, Title: tc.title}
				if err := tc.write(&v); err != nil {
					t.Errorf("%s: %v", tc.name, err)
					continue
				}
				if fixed {
					tc.want = 5
					tc.cols = slices.DeleteFunc(tc.cols, func(c string) bool { return c == "no" })
				}
				if got, want := ctRows(t, db), fmt.Sprintf("a %d %s", tc.want, tc.title); len(got) != 1 || got[0] != want {
					t.Errorf("%s: stored %q, want %q", tc.name, got, want)
				}
				if tc.cols != nil && !slices.Equal(v.seen, tc.cols) {
					t.Errorf("%s: the hooks got the columns %q, want %q", tc.name, v.seen, tc.cols)
				}
			}

			// Upserts that conflict and don't set the number keep the row's.
			if gpGenerates(db) {
				for name, write := range map[string]func(v *ctTicket) error{
					"orm.Upsert":       func(v *ctTicket) error { return repo.Upsert(ctx, v, query.OnConflict("ref")) },
					"query.Upsert":     func(v *ctTicket) error { return explicit.Upsert(ctx, v, query.OnConflict("ref")) },
					"query.UpsertMany": func(v *ctTicket) error { return explicit.UpsertMany(ctx, []ctTicket{*v}, query.OnConflict("ref")) },
				} {
					execAll(t, db, "DELETE FROM ct_ticket")
					if err := repo.Create(ctx, &ctTicket{Ref: "a", No: 5, Title: "old"}); err != nil {
						t.Fatal(err)
					}
					v := ctTicket{Ref: "a", Title: "new"}
					if err := write(&v); err != nil {
						t.Errorf("%s without a number: %v", name, err)
					}
					if got := ctRows(t, db); !slices.Equal(got, []string{"a 5 new"}) {
						t.Errorf("%s without a number: stored %q", name, got)
					}
					if name == "orm.Upsert" && v.No != 5 {
						t.Errorf("%s left %d in the struct, want 5", name, v.No)
					}
				}
			}

			for name, write := range map[string]func(v *ctTicket) error{
				"Updates": func(v *ctTicket) error { return repo.Updates(ctx, v, "No") },
				"Select":  func(v *ctTicket) error { return repo.Select("no").Update(ctx, v) },
			} {
				for _, no := range []int64{88, 0} {
					err := write(&ctTicket{Ref: "a", No: no})
					rows := ctRows(t, db)
					switch {
					case fixed:
						if err == nil {
							t.Errorf("%s of the number: no error, stored %q", name, rows)
						}
					case err != nil || !strings.HasPrefix(rows[0], fmt.Sprintf("a %d ", no)):
						t.Errorf("%s of the number %d: %v, stored %q", name, no, err, rows)
					}
				}
			}
		})
	}
}

// ctPlain maps the ticket table before it had a number.
type ctPlain struct {
	Ref   string `orm:"ref,pk,size:20"`
	Title string `orm:"title,size:20"`
}

func (ctPlain) TableName() string { return "ct_ticket" }

// TestAddCounterOutsideKey: AutoMigrate adds an autoincrement column to a table with rows,
// which the database numbers. On SQLite they get no number.
func TestAddCounterOutsideKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "ct_ticket")
			t.Cleanup(func() { dropTables(t, db, "ct_ticket") })
			if err := orm.AutoMigrate[ctPlain](ctx, db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ctPlain](db).CreateInBatches(ctx, []*ctPlain{{Ref: "a"}, {Ref: "b"}}, 0); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := orm.AutoMigrate[ctTicket](ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			if !gpGenerates(db) {
				return
			}
			next := ctTicket{Ref: "c"}
			if err := orm.NewRepo[ctTicket](db).Create(ctx, &next); err != nil {
				t.Fatal(err)
			}
			if got := ctRows(t, db); !slices.Equal(got, []string{"a 1 ", "b 2 ", "c 3 "}) || next.No != 3 {
				t.Errorf("stored %q, and %d in the struct", got, next.No)
			}
		})
	}
}

// TestCounterOnPlainColumn: on a table whose column the database doesn't generate, an insert
// stores the number that is set.
func TestCounterOnPlainColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "ct_ticket")
			t.Cleanup(func() { dropTables(t, db, "ct_ticket") })
			execAll(t, db, "CREATE TABLE ct_ticket (ref VARCHAR(20) NOT NULL PRIMARY KEY, no BIGINT NULL, title VARCHAR(20) NOT NULL)")
			repo, explicit := orm.NewRepo[ctTicket](db), query.NewRepo[ctTicket](db)
			if err := errors.Join(
				repo.Create(ctx, &ctTicket{Ref: "a", No: 1}),
				repo.CreateInBatches(ctx, []*ctTicket{{Ref: "b", No: 2}, {Ref: "c", No: 3}}, 0),
				repo.Upsert(ctx, &ctTicket{Ref: "d", No: 4}, query.OnConflict("ref")),
				explicit.Insert(ctx, &ctTicket{Ref: "e", No: 5}),
				explicit.InsertMany(ctx, []ctTicket{{Ref: "f", No: 6}, {Ref: "g", No: 7}}),
				explicit.UpsertMany(ctx, []ctTicket{{Ref: "h", No: 8}, {Ref: "i", No: 9}}, query.OnConflict("ref")),
			); err != nil {
				t.Fatal(err)
			}
			if got, want := strings.Join(ctRows(t, db), ","), "a 1 ,b 2 ,c 3 ,d 4 ,e 5 ,f 6 ,g 7 ,h 8 ,i 9 "; got != want {
				t.Errorf("stored %q, want %q", got, want)
			}
			if !gpGenerates(db) {
				for name, err := range map[string]error{
					"Create":     repo.Create(ctx, &ctTicket{Ref: "j"}),
					"InsertMany": explicit.InsertMany(ctx, []ctTicket{{Ref: "k", No: 11}, {Ref: "l"}}),
				} {
					if err == nil || !strings.Contains(err.Error(), "field No of ctTicket is not set") {
						t.Errorf("%s without a number: %v; want an error that names the field", name, err)
					}
				}
				if n := len(ctRows(t, db)); n != 9 {
					t.Errorf("%d rows, want 9", n)
				}
			}
		})
	}
}

// ctPair counts both columns of its key, which only Postgres can.
type ctPair struct {
	A    int64  `orm:"a,pk,autoincrement"`
	B    int64  `orm:"b,pk,autoincrement"`
	Note string `orm:"note,size:20"`
}

// TestTwoCounters: a model may have two autoincrement columns. Where a table can't, its
// server refuses to make one, and rows that set both go into a table made otherwise.
func TestTwoCounters(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "ct_pair")
			t.Cleanup(func() { dropTables(t, db, "ct_pair") })
			err := orm.AutoMigrate[ctPair](ctx, db)
			both := db.Dialect().Features().Has(dialect.FeatTransactionalDDL) && gpGenerates(db) && err == nil
			switch {
			case b.id == conformance.BackendPostgres && err != nil, b.id == conformance.BackendSQLite && err != nil:
				t.Fatal(err)
			case err != nil:
				execAll(t, db, "CREATE TABLE ct_pair (a BIGINT NOT NULL, b BIGINT NOT NULL, note VARCHAR(20) NOT NULL, PRIMARY KEY (a, b))")
			}
			repo, explicit := orm.NewRepo[ctPair](db), query.NewRepo[ctPair](db)
			if err := errors.Join(
				repo.Create(ctx, &ctPair{A: 100, B: 200}),
				explicit.InsertMany(ctx, []ctPair{{A: 101, B: 200}, {A: 100, B: 201}}),
				repo.Upsert(ctx, &ctPair{A: 100, B: 200, Note: "x"}, query.OnConflict("a", "b")),
			); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, 100, 200); err != nil || got.Note != "x" {
				t.Errorf("Get(100, 200) = %+v, %v", got, err)
			}
			if !both {
				if err := repo.Create(ctx, &ctPair{A: 7}); err == nil {
					t.Error("a row without a value the database can't generate: no error")
				}
				if n, err := repo.Count(ctx); err != nil || n != 3 {
					t.Errorf("Count = %d, %v; want 3", n, err)
				}
				return
			}
			vs := []*ctPair{{}, {A: 9}, {B: 9}, {}}
			if err := repo.CreateInBatches(ctx, vs, 0); err != nil {
				t.Fatal(err)
			}
			if err := explicit.InsertMany(ctx, []ctPair{{}, {A: 90}, {}}); err != nil {
				t.Fatal(err)
			}
			one := ctPair{}
			if err := explicit.Insert(ctx, &one); err != nil {
				t.Fatal(err)
			}
			for _, v := range append(vs, &one) {
				if got, err := repo.Get(ctx, v.A, v.B); err != nil || v.A == 0 || v.B == 0 {
					t.Errorf("Get(%d, %d) = %+v, %v", v.A, v.B, got, err)
				}
			}
			if vs[1].A != 9 || vs[2].B != 9 {
				t.Errorf("a set part changed: %+v, %+v", vs[1], vs[2])
			}
		})
	}
}
