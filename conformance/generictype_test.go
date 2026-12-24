package conformance_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type gtcItem struct {
	ID    int64
	Label string `gorm:"type:string;size:40"`
	Raw   []byte `gorm:"type:bytes"`
	Count int32  `gorm:"type:uint"`
}

func (gtcItem) TableName() string { return "gtc_items" }

// gtcKey keeps a string in a binary column, whose order is that of its bytes on
// every server, whatever the collation of its text columns.
type gtcKey struct {
	ID  int64
	Key string `gorm:"type:bytes"`
}

func (gtcKey) TableName() string { return "gtc_keys" }

func gtcMigrate[T any](t *testing.T, db *liteorm.DB, table string) {
	t.Helper()
	dropTables(t, db, table)
	t.Cleanup(func() { dropTables(t, db, table) })
	if err := orm.AutoMigrate[T](context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if ch, err := orm.Diff[T](context.Background(), db); err != nil || !ch.Empty() {
		t.Errorf("Diff = %+v, %v; want none", ch, err)
	}
}

// TestGenericColumnTypes: type:bytes, type:string and type:uint take each server's own
// column type, and the values come back as they were written: a text of digits is not
// turned into a number, as it is in a column of a type SQLite does not know.
func TestGenericColumnTypes(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			gtcMigrate[gtcItem](t, db, "gtc_items")
			in := gtcItem{Label: "007", Raw: []byte{0, 0xff}, Count: 3}
			if err := orm.NewRepo[gtcItem](db).Create(ctx, &in); err != nil {
				t.Fatal(err)
			}
			if got, err := orm.NewRepo[gtcItem](db).Get(ctx, in.ID); err != nil || !reflect.DeepEqual(got, in) {
				t.Errorf("read %+v, %v; want %+v", got, err, in)
			}
		})
		t.Run(string(b.id)+"/StringInBinary", func(t *testing.T) {
			if db.Dialect().Features().Has(dialect.FeatOutput) {
				t.Skip("SQL Server converts no string to a binary value")
			}
			gtcMigrate[gtcKey](t, db, "gtc_keys")
			want := []gtcKey{{Key: "0012"}, {Key: "Zz"}, {Key: "a0"}, {Key: "a0V"}}
			for _, i := range []int{2, 0, 3, 1} {
				if err := orm.NewRepo[gtcKey](db).Create(ctx, &want[i]); err != nil {
					t.Fatal(err)
				}
			}
			key := query.Col[string]("key")
			got, err := query.Select[gtcKey](db).OrderBy(query.Asc(key)).All(ctx)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("rows %+v, %v; want %+v", got, err, want)
			}
			if n, err := query.Select[gtcKey](db).Filter(key.Eq("0012")).Count(ctx); err != nil || n != 1 {
				t.Errorf("filter by key: %d, %v", n, err)
			}
		})
	}
}
