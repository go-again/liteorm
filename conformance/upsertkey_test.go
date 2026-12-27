package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

// ukDoc has a key that the caller assigns and a second unique column.
type ukDoc struct {
	Code  string `orm:"code,pk,size:20"`
	Slug  string `orm:"slug,unique,size:20"`
	Title string `orm:"title,size:20"`
}

// ukPart has a composite key and a unique index over a part of it and another column.
type ukPart struct {
	Shop  string `orm:"shop,pk,size:20,uniqueindex:ux_uk_parts:1"`
	Code  string `orm:"code,pk,size:20"`
	Slug  string `orm:"slug,size:20,uniqueindex:ux_uk_parts:2"`
	Title string `orm:"title,size:20"`
}

// ukName has nothing to update beside its key and unique column.
type ukName struct {
	Code string `orm:"code,pk,size:20"`
	Slug string `orm:"slug,unique,size:20"`
}

func (ukDoc) TableName() string  { return "uk_docs" }
func (ukPart) TableName() string { return "uk_parts" }
func (ukName) TableName() string { return "uk_names" }

func upserts[T any](b liveDB) map[string]func(v *T, oc query.OnConflictSpec) error {
	ctx, o, q := context.Background(), orm.NewRepo[T](b.db), query.NewRepo[T](b.db)
	return map[string]func(v *T, oc query.OnConflictSpec) error{
		"orm Upsert":          func(v *T, oc query.OnConflictSpec) error { return o.Upsert(ctx, v, oc) },
		"orm UpsertInBatches": func(v *T, oc query.OnConflictSpec) error { return o.UpsertInBatches(ctx, []*T{v}, oc, 0) },
		"query Upsert":        func(v *T, oc query.OnConflictSpec) error { return q.Upsert(ctx, v, oc) },
		"query UpsertMany":    func(v *T, oc query.OnConflictSpec) error { return q.UpsertMany(ctx, []T{*v}, oc) },
	}
}

func checkRows[T comparable](t *testing.T, b liveDB, want ...T) {
	t.Helper()
	got, err := query.Select[T](b.db).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the table holds %v, want %v", got, want)
	}
}

// TestUpsertKeepsTheKey: without DoUpdate an upsert that meets a row by another unique
// column updates the row and leaves its key alone. A key that is named changes.
func TestUpsertKeepsTheKey(t *testing.T) {
	ctx := context.Background()
	tables := []string{"uk_docs", "uk_parts", "uk_names"}
	code := query.Col[string]("code")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ukDoc{}, ukPart{}, ukName{}}); err != nil {
				t.Fatal(err)
			}
			onSlug := query.OnConflict("slug")
			for name, upsert := range upserts[ukDoc](b) {
				t.Run(name, func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM uk_docs")
					if err := upsert(&ukDoc{"k1", "a", "one"}, onSlug); err != nil {
						t.Fatal(err)
					}
					v := &ukDoc{"k2", "a", "two"}
					if err := upsert(v, onSlug); err != nil {
						t.Fatal(err)
					}
					checkRows(t, b, ukDoc{"k1", "a", "two"})
					if v.Code != "k2" {
						t.Errorf("the model has the key %q, want its own", v.Code)
					}
					if err := upsert(&ukDoc{"k1", "b", "three"}, query.OnConflict("code")); err != nil {
						t.Fatal(err)
					}
					checkRows(t, b, ukDoc{"k1", "b", "three"})
					if err := upsert(&ukDoc{"k3", "b", "four"}, onSlug.DoUpdate("code")); err != nil {
						t.Fatal(err)
					}
					checkRows(t, b, ukDoc{"k3", "b", "three"})
					if err := upsert(&ukDoc{"k4", "b", "five"}, onSlug.Set(code.To("k5"))); err != nil {
						t.Fatal(err)
					}
					checkRows(t, b, ukDoc{"k5", "b", "three"})
				})
			}
			for name, upsert := range upserts[ukPart](b) {
				t.Run(name+" of a composite key", func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM uk_parts")
					for _, v := range []*ukPart{{"s", "k1", "a", "one"}, {"s", "k2", "a", "two"}} {
						if err := upsert(v, query.OnConflict("shop", "slug")); err != nil {
							t.Fatal(err)
						}
					}
					checkRows(t, b, ukPart{"s", "k1", "a", "two"})
				})
			}
			for name, upsert := range upserts[ukName](b) {
				t.Run(name+" with nothing to update", func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM uk_names")
					if err := upsert(&ukName{"k1", "a"}, onSlug); err == nil || !strings.Contains(err.Error(), "has no columns to update: use DoNothing") {
						t.Errorf("err = %v, want one that names DoNothing", err)
					}
					for _, code := range []string{"k1", "k2"} {
						if err := upsert(&ukName{code, "a"}, onSlug.DoNothing()); err != nil {
							t.Fatal(err)
						}
					}
					checkRows(t, b, ukName{"k1", "a"})
				})
			}
		})
	}
}

// ukAuto has a key that the database assigns, and ukZero one that it assigns when it is zero.
type ukAuto struct {
	ID   int64  `orm:"id,pk"`
	Slug string `orm:"slug,unique,size:20"`
}

type ukZero struct {
	ID   int64  `orm:"id,pk,omitzero"`
	Slug string `orm:"slug,unique,size:20"`
}

func (ukAuto) TableName() string { return "uk_autos" }
func (ukZero) TableName() string { return "uk_zeros" }

// TestUpsertRefusesAnAssignedKey: no upsert of either front-end gives an existing row
// another key when the database assigns it, also when DoUpdate or Set names the key.
func TestUpsertRefusesAnAssignedKey(t *testing.T) {
	ctx := context.Background()
	id := query.Col[int64]("id")
	specs := map[string]query.OnConflictSpec{
		"DoUpdate": query.OnConflict("slug").DoUpdate("id"),
		"Set":      query.OnConflict("slug").Set(id.To(9)),
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "uk_autos", "uk_zeros")
			t.Cleanup(func() { dropTables(t, b.db, "uk_autos", "uk_zeros") })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ukAuto{}, ukZero{}}); err != nil {
				t.Fatal(err)
			}
			auto, zero := ukAuto{Slug: "a"}, ukZero{Slug: "a"}
			if err := query.NewRepo[ukAuto](b.db).Insert(ctx, &auto); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[ukZero](b.db).Insert(ctx, &zero); err != nil {
				t.Fatal(err)
			}
			for name, oc := range specs {
				for call, upsert := range upserts[ukAuto](b) {
					if err := upsert(&ukAuto{ID: 9, Slug: "a"}, oc); err == nil || !strings.Contains(err.Error(), `column "id"`) {
						t.Errorf("%s with %s: %v, want an error that names the key", call, name, err)
					}
				}
				for call, upsert := range upserts[ukZero](b) {
					if err := upsert(&ukZero{ID: 9, Slug: "a"}, oc); err == nil || !strings.Contains(err.Error(), `column "id"`) {
						t.Errorf("%s with %s, omitzero: %v, want an error that names the key", call, name, err)
					}
				}
			}
			checkRows(t, b, auto)
			checkRows(t, b, zero)
		})
	}
}
