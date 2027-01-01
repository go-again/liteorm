package conformance_test

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/gen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type bitRow struct {
	ID    int64  `orm:"id,pk,noauto"`
	Flags []byte `orm:"flags,type:bit(12)"`
	Wide  []byte `orm:"wide,type:bit(64)"`
	On    bool   `orm:"is_on,type:bit(1)"`
}

func (bitRow) TableName() string { return "bit_rows" }

// TestBitColumn compares the bytes of a BIT column with it as the bits they are, and
// generates the model that does so.
func TestBitColumn(t *testing.T) {
	ctx := t.Context()
	flags, wide, on := query.Col[[]byte]("flags"), query.Col[[]byte]("wide"), query.Col[bool]("is_on")
	for _, b := range unsignedBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bit_rows")
			t.Cleanup(func() { dropTables(t, b.db, "bit_rows") })
			if err := orm.AutoMigrate[bitRow](context.Background(), b.db); err != nil {
				t.Fatal(err)
			}
			models, err := gen.FromDB(ctx, b.db, "bit_rows")
			if err != nil {
				t.Fatal(err)
			}
			var src bytes.Buffer
			if err := gen.WriteModels(&src, "models", models...); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"[]byte `orm:\"flags,type:bit(12)\"`", "[]byte `orm:\"wide,type:bit(64)\"`", "*bool `orm:\"is_on,type:bit(1)\"`"} {
				if !strings.Contains(strings.Join(strings.Fields(src.String()), " "), want) {
					t.Errorf("the model has no %s:\n%s", want, src.String())
				}
			}

			repo := orm.NewRepo[bitRow](b.db)
			rows := []*bitRow{
				{ID: 1, Flags: []byte{0x0a, 0xbc}, Wide: bytes.Repeat([]byte{0xff}, 8), On: true},
				{ID: 2, Flags: []byte{0x00, 0x31}, Wide: make([]byte, 8)}, // 0x31 is the digit 1
				{ID: 3, Flags: []byte{0x00, 0x01}, Wide: []byte{0x80, 0, 0, 0, 0, 0, 0, 0}},
			}
			if err := repo.CreateMany(ctx, rows, 0); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[bitRow](b.db).InsertMany(ctx, []bitRow{{ID: 4}}); err != nil {
				t.Fatal(err)
			}
			for _, want := range rows {
				got, err := repo.Get(ctx, want.ID)
				if err != nil || !reflect.DeepEqual(got, *want) {
					t.Errorf("row %d is %+v, %v; want %+v", want.ID, got, err, *want)
				}
				for what, p := range map[string]query.Predicate{
					"flags": flags.Eq(want.Flags), "flags in a list": flags.In(want.Flags), "wide": wide.Eq(want.Wide),
				} {
					ids, err := query.Pluck(ctx, query.Select[bitRow](b.db).Filter(p), query.Col[int64]("id"))
					if err != nil || !reflect.DeepEqual(ids, []int64{want.ID}) {
						t.Errorf("the rows with the %s of row %d are %v, %v", what, want.ID, ids, err)
					}
				}
				if err := repo.Save(ctx, &got); err != nil {
					t.Error(err)
				}
				if again, err := repo.Get(ctx, want.ID); err != nil || !reflect.DeepEqual(again, *want) {
					t.Errorf("saving row %d made it %+v, %v", want.ID, again, err)
				}
			}
			if n, err := query.Select[bitRow](b.db).Filter(on.Eq(true)).Count(ctx); err != nil || n != 1 {
				t.Errorf("%d rows are on, %v", n, err)
			}
			n, err := query.Update[bitRow](b.db).Set(flags.To([]byte{0x0f, 0x00})).Where("id = ?", 4).Exec(ctx)
			if err != nil || n != 1 {
				t.Errorf("an update of %d rows, %v", n, err)
			}
			if got, err := repo.Get(ctx, int64(4)); err != nil || !bytes.Equal(got.Flags, []byte{0x0f, 0x00}) || got.Wide != nil {
				t.Errorf("row 4 is %+v, %v", got, err)
			}
		})
	}
}
