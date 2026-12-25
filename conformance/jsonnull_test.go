package conformance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// jnNothing is a value whose JSON is null.
type jnNothing struct{ Name string }

func (jnNothing) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// jnRow holds each kind of JSON value that can be null. The zero row stores NULL in the
// first six, and a null in the others: a struct can't hold a NULL, and the column of a
// notnull field neither.
type jnRow struct {
	ID       int64           `orm:"id,pk,noauto"`
	List     []string        `orm:"list,codec:json"`
	Map      map[string]int  `orm:"map_col,codec:json"`
	Any      any             `orm:"any_col,codec:json"`
	Raw      json.RawMessage `orm:"raw_col,codec:json"`
	Ptr      *jnNothing      `orm:"ptr,codec:json"`
	Gorm     []string        `gorm:"column:gorm_col;serializer:json"`
	Struct   jnNothing       `orm:"struct_col,codec:json"`
	Must     []string        `orm:"must,codec:json,notnull"`
	MustGorm []string        `gorm:"column:must_gorm;serializer:json;not null"`
}

func (jnRow) TableName() string { return "jn_rows" }

var (
	jnNullable = []string{"list", "map_col", "any_col", "raw_col", "ptr", "gorm_col"}
	jnNotNull  = []string{"struct_col", "must", "must_gorm"}
)

// jnDefault has a default an insert stores for a zero value, and one it doesn't.
type jnDefault struct {
	ID    int64    `orm:"id,pk,noauto"`
	Zero  []string `orm:"zero,codec:json,size:40,default:'[\"x\"]',omitzero"`
	Plain []string `orm:"plain,codec:json,size:40,default:'[\"x\"]'"`
}

func (jnDefault) TableName() string { return "jn_defaults" }

// jnHand has a column that is NOT NULL in the database only.
type jnHand struct {
	ID   int64    `orm:"id,pk,noauto"`
	List []string `orm:"list,codec:json"`
}

func (jnHand) TableName() string { return "jn_hand" }

// TestJSONNull: a value whose JSON is null is stored as NULL in a column that can hold one
// for a field that can read it back, by every write, and as null elsewhere.
func TestJSONNull(t *testing.T) {
	ctx := context.Background()
	full := func(id int64) *jnRow {
		return &jnRow{ID: id, List: []string{"a"}, Map: map[string]int{"a": 1}, Any: "a", Raw: json.RawMessage(`{"a":1}`), Gorm: []string{"a"}, Must: []string{"a"}, MustGorm: []string{"a"}}
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			tables := []string{"jn_rows", "jn_defaults", "jn_hand"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{jnRow{}, jnDefault{}}); err != nil {
				t.Fatal(err)
			}
			rows, ins := orm.NewRepo[jnRow](db), query.NewRepo[jnRow](db)
			holds := func(col, what string, id int64) bool {
				t.Helper()
				n, err := query.Select[jnRow](db).Where(fmt.Sprintf("%s %s", col, what)).Filter(query.Col[int64]("id").Eq(id)).Count(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return n == 1
			}
			check := func(t *testing.T, id int64) {
				t.Helper()
				for _, c := range jnNullable {
					if !holds(c, "IS NULL", id) {
						t.Errorf("%s is not NULL", c)
					}
				}
				for _, c := range jnNotNull {
					if !holds(c, "= 'null'", id) {
						t.Errorf("%s is not the JSON null", c)
					}
				}
				got, err := rows.Get(ctx, id)
				if err != nil || got.List != nil || got.Map != nil || got.Any != nil || got.Raw != nil || got.Ptr != nil || got.Gorm != nil || got.Must != nil || got.MustGorm != nil {
					t.Errorf("read back %+v, %v; want the zero row", got, err)
				}
			}
			id := query.Col[int64]("id")
			oc := query.OnConflict("id")
			for i, w := range []struct {
				name  string
				write func(id int64) error
			}{
				{"Create", func(id int64) error { return rows.Create(ctx, &jnRow{ID: id}) }},
				{"null values", func(id int64) error {
					return rows.Create(ctx, &jnRow{ID: id, Raw: json.RawMessage("null"), Ptr: &jnNothing{Name: "a"}})
				}},
				{"CreateInBatches", func(id int64) error { return rows.CreateInBatches(ctx, []*jnRow{{ID: id}, full(id + 100)}, 10) }},
				{"Insert", func(id int64) error { return ins.Insert(ctx, &jnRow{ID: id}) }},
				{"InsertMany", func(id int64) error { return ins.InsertMany(ctx, []jnRow{{ID: id}, *full(id + 100)}) }},
				{"Update", func(id int64) error {
					if err := rows.Create(ctx, full(id)); err != nil {
						return err
					}
					return rows.Update(ctx, &jnRow{ID: id})
				}},
				{"Updates", func(id int64) error {
					if err := rows.Create(ctx, full(id)); err != nil {
						return err
					}
					return rows.Updates(ctx, &jnRow{ID: id}, "list", "map_col", "any_col", "raw_col", "ptr", "gorm_col", "must", "must_gorm")
				}},
				{"Save", func(id int64) error {
					if err := rows.Save(ctx, full(id)); err != nil {
						return err
					}
					return rows.Save(ctx, &jnRow{ID: id})
				}},
				{"Upsert", func(id int64) error {
					if err := rows.Upsert(ctx, full(id), oc); err != nil {
						return err
					}
					return rows.Upsert(ctx, &jnRow{ID: id}, oc)
				}},
				{"query Upsert", func(id int64) error {
					if err := ins.Insert(ctx, full(id)); err != nil {
						return err
					}
					return ins.Upsert(ctx, &jnRow{ID: id}, oc)
				}},
				{"Set", func(id int64) error {
					if err := rows.Create(ctx, full(id)); err != nil {
						return err
					}
					_, err := query.Update[jnRow](db).Set(
						query.Col[[]string]("list").To(nil), query.Col[map[string]int]("map_col").To(nil), query.Col[any]("any_col").To(nil),
						query.Col[json.RawMessage]("raw_col").To(json.RawMessage("null")), query.Col[*jnNothing]("ptr").To(&jnNothing{}),
						query.Col[[]string]("gorm_col").To(nil), query.Col[[]string]("must").To([]string(nil)), query.Col[[]string]("must_gorm").To(nil),
					).Where("id = ?", id).Exec(ctx)
					return err
				}},
			} {
				t.Run(w.name, func(t *testing.T) {
					at := int64(i + 1)
					if err := w.write(at); err != nil {
						t.Fatal(err)
					}
					check(t, at)
				})
			}

			t.Run("defaults", func(t *testing.T) {
				v := &jnDefault{ID: 1}
				if err := orm.NewRepo[jnDefault](db).Create(ctx, v); err != nil {
					t.Fatal(err)
				}
				got, err := orm.NewRepo[jnDefault](db).Get(ctx, 1)
				if err != nil || !slices.Equal(v.Zero, []string{"x"}) || !slices.Equal(got.Zero, v.Zero) || got.Plain != nil {
					t.Errorf("stored %+v, %v; want the default of the omitzero field only", got, err)
				}
			})

			// A condition compares with the JSON null, which a row of before holds, and not
			// with NULL, which is neither equal nor unequal to anything.
			t.Run("conditions", func(t *testing.T) {
				execAll(t, db, "DELETE FROM jn_rows")
				old, set := full(2), full(3)
				for _, v := range []*jnRow{{ID: 1}, old, set} {
					if err := rows.Create(ctx, v); err != nil {
						t.Fatal(err)
					}
				}
				execAll(t, db, "UPDATE jn_rows SET list = 'null', raw_col = 'null' WHERE id = 2")
				if got, err := rows.Get(ctx, 2); err != nil || got.List != nil || string(got.Raw) != "null" {
					t.Errorf("a row with the text null = %+v, %v; want a nil list", got, err)
				}
				list := query.Col[[]string]("list")
				for name, c := range map[string]struct {
					p    query.Predicate
					want []int64
				}{
					"Eq nil":           {list.Eq(nil), []int64{2}},
					"Ne nil":           {list.Ne(nil), []int64{3}},
					"In nil and a":     {list.In(nil, []string{"a"}), []int64{2, 3}},
					"NotIn nil":        {list.NotIn(nil, []string{"b"}), []int64{3}},
					"IsNull":           {list.IsNull(), []int64{1}},
					"IsNull or Eq nil": {query.Or(list.IsNull(), list.Eq(nil)), []int64{1, 2}},
					"notnull Eq nil":   {query.Col[[]string]("must").Eq(nil), []int64{1}},
				} {
					got, err := query.Pluck(ctx, query.Select[jnRow](db).Filter(c.p).OrderBy(query.Asc(id)), id)
					if err != nil || !slices.Equal(got, c.want) {
						t.Errorf("%s finds rows %v, %v; want %v", name, got, err, c.want)
					}
				}
				execAll(t, db, "UPDATE jn_rows SET list = NULL WHERE list = 'null'")
				if n, err := query.Select[jnRow](db).Filter(list.IsNull()).Count(ctx); n != 2 || err != nil {
					t.Errorf("%d rows are NULL after evening them out, %v; want 2", n, err)
				}
			})

			t.Run("a hand-made NOT NULL column", func(t *testing.T) {
				execAll(t, db, "CREATE TABLE jn_hand (id INTEGER PRIMARY KEY, list VARCHAR(40) NOT NULL)")
				if err := orm.NewRepo[jnHand](db).Create(ctx, &jnHand{ID: 1}); !liteorm.IsNotNullViolation(err) {
					t.Errorf("NULL into a column that is NOT NULL, where the field doesn't say so: %v; want ErrNotNull", err)
				}
			})
		})
	}
}
