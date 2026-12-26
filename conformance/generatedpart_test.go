package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// gpEdition has a composite key whose first column the database counts.
type gpEdition struct {
	ID    int64  `orm:"id,pk,autoincrement"`
	Lang  string `orm:"lang,pk,size:10"`
	Code  string `orm:"code,unique,size:20"`
	Hits  int64  `orm:"hits,default:(3),omitzero"`
	Title string `orm:"title,size:20"`
}

// gpLine has the counted column last, as a child of gpOrder.
type gpLine struct {
	GpOrderID int64  `gorm:"primaryKey"`
	No        *int64 `gorm:"primaryKey;autoIncrement:true"`
	Note      string `gorm:"size:20"`
}

type gpOrder struct {
	ID    int64
	Lines []gpLine
}

// gpPlain has integers in its key that nothing asks the database to count.
type gpPlain struct {
	ID   int64
	Part int64 `orm:"part,pk"`
}

func gpGenerates(db *liteorm.DB) bool { return db.Dialect().Features().Has(dialect.FeatIdentity) }

// gpRows returns the stored editions as "id lang code hits title", ordered by code.
func gpRows(t *testing.T, sess liteorm.Session) []string {
	t.Helper()
	rows, err := orm.NewRepo[gpEdition](sess).OrderBy(query.Asc(query.Col[string]("code"))).Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%d %s %s %d %s", r.ID, r.Lang, r.Code, r.Hits, r.Title))
	}
	return out
}

// TestGeneratedPartOfKey: the database generates the one column of a composite key that is
// tagged autoincrement for a row that doesn't set it, and stores the value of one that does.
// SQLite can't, so there the unset value is an error and nothing is stored.
func TestGeneratedPartOfKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db, generates := b.db, gpGenerates(b.db)
			drop := func() { dropTables(t, db, "gp_line", "gp_order", "gp_edition", "gp_plain") }
			drop()
			t.Cleanup(drop)
			models := []any{gpEdition{}, gpOrder{}, gpLine{}, gpPlain{}}
			for range 2 {
				if err := orm.AutoMigrateAll(ctx, db, models); err != nil {
					t.Fatal(err)
				}
			}
			for _, diff := range []func(context.Context, liteorm.Session) (orm.Changes, error){orm.Diff[gpEdition], orm.Diff[gpLine], orm.Diff[gpPlain]} {
				if ch, err := diff(ctx, db); err != nil || !ch.Empty() {
					t.Errorf("Diff = %+v, %v; want none", ch, err)
				}
			}
			editions, explicit := orm.NewRepo[gpEdition](db), query.NewRepo[gpEdition](db)
			clear := func() { execAll(t, db, "DELETE FROM gp_edition") }

			inserts := map[string]func(*gpEdition) error{
				"orm.Create": func(e *gpEdition) error { return editions.Create(ctx, e) },
				"orm.Save":   func(e *gpEdition) error { return editions.Save(ctx, e) },
				"orm.Upsert": func(e *gpEdition) error { return editions.Upsert(ctx, e, query.OnConflict("code")) },
				"orm.Upsert on the key": func(e *gpEdition) error {
					return editions.Upsert(ctx, e, query.OnConflict("id", "lang"))
				},
				"orm.CreateIfAbsent": func(e *gpEdition) error {
					ok, err := editions.CreateIfAbsent(ctx, e, "code")
					if err == nil && !ok {
						err = errors.New("nothing stored")
					}
					return err
				},
				"orm.CreateWithRelations": func(e *gpEdition) error { return editions.CreateWithRelations(ctx, e) },
				"query.Insert":            func(e *gpEdition) error { return explicit.Insert(ctx, e) },
				"query.Upsert":            func(e *gpEdition) error { return explicit.Upsert(ctx, e, query.OnConflict("code")) },
				"query.Upsert on the key": func(e *gpEdition) error {
					return explicit.Upsert(ctx, e, query.OnConflict("id", "lang"))
				},
				"query.InsertIfAbsent": func(e *gpEdition) error {
					ok, err := explicit.InsertIfAbsent(ctx, e, "code")
					if err == nil && !ok {
						err = errors.New("nothing stored")
					}
					return err
				},
			}
			for name, insert := range inserts {
				clear()
				// query.Repo writes a zero itself, where the orm package leaves it to the default.
				set := gpEdition{ID: 7000, Lang: "de", Code: "a", Hits: 1}
				if err := insert(&set); err != nil || set.ID != 7000 {
					t.Errorf("%s of a set key: %v, key %d", name, err, set.ID)
				}
				unset := gpEdition{Lang: "en", Code: "b", Hits: 2}
				err := insert(&unset)
				if !generates {
					if err == nil || !strings.Contains(err.Error(), "field ID of gpEdition is not set") {
						t.Errorf("%s without a key: %v; want an error that names the field", name, err)
					}
					if got := gpRows(t, db); !slices.Equal(got, []string{"7000 de a 1 "}) {
						t.Errorf("%s without a key stored %q", name, got)
					}
					continue
				}
				if err != nil || unset.ID == 0 || unset.ID == 7000 {
					t.Errorf("%s without a key: %v, key %d", name, err, unset.ID)
				}
				if got, want := gpRows(t, db), []string{"7000 de a 1 ", fmt.Sprintf("%d en b 2 ", unset.ID)}; !slices.Equal(got, want) {
					t.Errorf("%s stored %q, want %q", name, got, want)
				}
			}

			// A conflict on another column updates the row, which keeps its key, and the struct
			// gets the generated part of it.
			clear()
			first := gpEdition{ID: 41, Lang: "de", Code: "a", Hits: 1}
			if err := editions.Create(ctx, &first); err != nil {
				t.Fatal(err)
			}
			again := gpEdition{Lang: "de", Code: "a", Title: "new", Hits: 5}
			if !generates {
				again.ID = 41
			}
			if err := editions.Upsert(ctx, &again, query.OnConflict("code").DoUpdate("title", "hits")); err != nil || again.ID != 41 {
				t.Errorf("Upsert of a known code: %v, key %d; want 41", err, again.ID)
			}
			again.Title = "saved"
			if err := editions.Save(ctx, &again); err != nil {
				t.Error(err)
			}
			if got := gpRows(t, db); !slices.Equal(got, []string{"41 de a 5 saved"}) {
				t.Errorf("after the upsert and Save: %q", got)
			}

			// Rows with and without a key in one batch.
			batch := func() []*gpEdition {
				return []*gpEdition{{Lang: "x", Code: "a"}, {Lang: "x", Code: "b", Hits: 9}, {ID: 9000, Lang: "x", Code: "c"}, {ID: 9000, Lang: "y", Code: "d"}, {ID: 9000, Lang: "z", Code: "e", Hits: 8}, {Lang: "x", Code: "f"}}
			}
			batches := map[string]func([]*gpEdition) error{
				"orm.CreateInBatches":      func(vs []*gpEdition) error { return editions.CreateInBatches(ctx, vs, 0) },
				"orm.CreateInBatches of 2": func(vs []*gpEdition) error { return editions.CreateInBatches(ctx, vs, 2) },
				"orm.UpsertInBatches": func(vs []*gpEdition) error {
					return editions.UpsertInBatches(ctx, vs, query.OnConflict("code"), 0)
				},
				"query.InsertMany": func(vs []*gpEdition) error { return explicit.InsertMany(ctx, gpValues(vs)) },
				"query.UpsertMany": func(vs []*gpEdition) error {
					return explicit.UpsertMany(ctx, gpValues(vs), query.OnConflict("code"))
				},
			}
			for name, insert := range batches {
				clear()
				vs := batch()
				err := insert(vs)
				if !generates {
					if err == nil || !strings.Contains(err.Error(), "field ID of gpEdition is not set") {
						t.Errorf("%s: %v; want an error that names the field", name, err)
					}
					if got := gpRows(t, db); len(got) > 0 {
						t.Errorf("%s stored %q beside its error", name, got)
					}
					vs = vs[2:5]
					if err = insert(vs); err != nil {
						t.Errorf("%s of set keys: %v", name, err)
					}
				}
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				got, err := editions.OrderBy(query.Asc(query.Col[string]("code"))).Find(ctx)
				if err != nil || len(got) != len(vs) {
					t.Errorf("%s stored %+v, %v", name, got, err)
					continue
				}
				seen := map[string]bool{}
				for i, g := range got {
					v := vs[i]
					hits := v.Hits
					if hits == 0 && strings.HasPrefix(name, "orm.") {
						hits = 3
					}
					readBack := strings.HasPrefix(name, "orm.CreateIn")
					if g.ID == 0 || v.ID != 0 && g.ID != v.ID || g.Lang != v.Lang || g.Code != v.Code || strings.HasPrefix(name, "orm.") && g.Hits != hits && hits != 3 || readBack && v.ID == 0 {
						t.Errorf("%s: row %+v for %+v", name, g, v)
					}
					if k := fmt.Sprint(g.ID, g.Lang); seen[k] {
						t.Errorf("%s: the key %s twice", name, k)
					} else {
						seen[k] = true
					}
				}
			}

			// A child whose key is its owner's and a counted one.
			nine := int64(9)
			order := gpOrder{Lines: []gpLine{{Note: "one"}, {Note: "two", No: &nine}, {Note: "three"}}}
			if !generates {
				one, three := int64(1), int64(3)
				order.Lines[0].No, order.Lines[2].No = &one, &three
			}
			if err := orm.NewRepo[gpOrder](db).CreateWithRelations(ctx, &order); err != nil {
				t.Fatal(err)
			}
			lines, err := orm.NewRepo[gpLine](db).Find(ctx)
			if err != nil || len(lines) != 3 {
				t.Fatalf("lines %+v, %v", lines, err)
			}
			for _, l := range order.Lines {
				if l.No == nil {
					t.Errorf("line %q got no number", l.Note)
					continue
				}
				got, err := orm.NewRepo[gpLine](db).Get(ctx, order.ID, *l.No)
				if err != nil || got.Note != l.Note {
					t.Errorf("Get(%d, %d) = %+v, %v; want %q", order.ID, *l.No, got, err, l.Note)
				}
			}

			// Without the option an integer in a composite key stays the caller's.
			if err := orm.NewRepo[gpPlain](db).Create(ctx, &gpPlain{Part: 5}); err != nil {
				t.Fatal(err)
			}
			if p, err := orm.NewRepo[gpPlain](db).Get(ctx, 0, 5); err != nil || p.Part != 5 {
				t.Errorf("Get(0, 5) = %+v, %v", p, err)
			}
		})
	}
}

func gpValues(vs []*gpEdition) []gpEdition {
	out := make([]gpEdition, len(vs))
	for i, v := range vs {
		out[i] = *v
	}
	return out
}

// TestUncountedPartOfKey: on a table whose column the database doesn't generate, as one made
// before the model asked for it, an insert that leaves the column out is an error and stores
// nothing, on MySQL also without strict mode.
func TestUncountedPartOfKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if !gpGenerates(b.db) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "gp_edition")
			t.Cleanup(func() { dropTables(t, db, "gp_edition") })
			execAll(t, db, "CREATE TABLE gp_edition (id BIGINT NOT NULL, lang VARCHAR(10) NOT NULL, code VARCHAR(20) NOT NULL UNIQUE, hits BIGINT NOT NULL DEFAULT 3, title VARCHAR(20) NOT NULL, PRIMARY KEY (id, lang))")
			err := db.RunPinned(ctx, func(db *liteorm.DB) error {
				if db.Dialect().Features().Has(dialect.FeatOnDuplicateKey) {
					execAll(t, db, "SET SESSION sql_mode = ''")
					defer execAll(t, db, "SET SESSION sql_mode = DEFAULT")
				}
				editions, explicit := orm.NewRepo[gpEdition](db), query.NewRepo[gpEdition](db)
				for name, insert := range map[string]func() error{
					"Create": func() error { return editions.Create(ctx, &gpEdition{Lang: "a", Code: "a"}) },
					"Upsert": func() error { return editions.Upsert(ctx, &gpEdition{Lang: "b", Code: "b"}, query.OnConflict("code")) },
					"CreateIfAbsent": func() error {
						_, err := editions.CreateIfAbsent(ctx, &gpEdition{Lang: "c", Code: "c"}, "code")
						return err
					},
					"CreateInBatches": func() error {
						return editions.CreateInBatches(ctx, []*gpEdition{{Lang: "d", Code: "d"}, {Lang: "e", Code: "e"}}, 0)
					},
					"UpsertInBatches": func() error {
						return editions.UpsertInBatches(ctx, []*gpEdition{{Lang: "f", Code: "f"}, {Lang: "g", Code: "g"}}, query.OnConflict("code"), 0)
					},
					"Insert": func() error { return explicit.Insert(ctx, &gpEdition{Lang: "h", Code: "h"}) },
					"InsertMany": func() error {
						return explicit.InsertMany(ctx, []gpEdition{{Lang: "i", Code: "i"}, {Lang: "j", Code: "j"}})
					},
					"UpsertMany": func() error {
						return explicit.UpsertMany(ctx, []gpEdition{{Lang: "k", Code: "k"}, {Lang: "l", Code: "l"}}, query.OnConflict("code"))
					},
				} {
					if err := insert(); err == nil {
						t.Errorf("%s: no error", name)
					}
				}
				if got := gpRows(t, db); len(got) > 0 {
					t.Errorf("stored %q", got)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
