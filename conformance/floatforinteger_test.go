package conformance_test

import (
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type ffiRow struct {
	ID int64 `orm:"id,pk,noauto"`
	N  int64
}

func (ffiRow) TableName() string { return "ffi_rows" }

// TestFloatForInteger: a number with a fraction is equal to no integer, on any backend. One
// that refuses to compare the two does it with an error.
func TestFloatForInteger(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ffi_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ffi_rows") })
			if err := orm.AutoMigrate[ffiRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ffiRow](b.db).Create(ctx, &ffiRow{ID: 1, N: 2}); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				arg  any
				want int64
			}{{2.0, 1}, {float32(2), 1}, {2.5, 0}, {float32(2.5), 0}, {1.9999, 0}} {
				n, err := query.Select[ffiRow](b.db).Where("n = ?", c.arg).Count(ctx)
				if n != c.want || err != nil && c.want > 0 {
					t.Errorf("%d rows with n = %T(%v), %v; want %d", n, c.arg, c.arg, err, c.want)
				}
			}
		})
	}
}
