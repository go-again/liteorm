package conformance_test

import (
	"context"
	"testing"
	"time"

	"liteorm.org/orm"
)

// svdFull declares the defaults that svdGorm and svdNative leave to the database.
type svdFull struct {
	ID    int64
	Code  int    `orm:"code,default:7"`
	Label string `orm:"label,type:varchar(20),default:none"`
}

type svdGorm struct {
	ID    int64
	Code  *int      `gorm:"default:(-)"`
	Label *string   `gorm:"type:varchar(20);default:(-)"`
	Since time.Time `gorm:"default:2001-02-03"`
	At    time.Time `gorm:"default:2001-02-03 04:05:06"`
}

type svdNative struct {
	ID    int64
	Code  *int      `orm:"code,default:(-),omitzero"`
	Label *string   `orm:"label,type:varchar(20),default:(-),omitzero"`
	Since time.Time `orm:"since,default:2001-02-03,omitzero"`
	At    time.Time `orm:"at,default:2001-02-03 04:05:06,omitzero"`
}

func (svdFull) TableName() string   { return "svd_rows" }
func (svdGorm) TableName() string   { return "svd_rows" }
func (svdNative) TableName() string { return "svd_rows" }

// TestServerDefault: default:(-) says that the database gives the column a value in a way
// the model doesn't describe. The DDL has no default for it, and an insert that doesn't set
// the field reads the column back. A time column takes a date without quotes as its default.
func TestServerDefault(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id)+"/gorm tag", func(t *testing.T) {
			serverDefault(t, b, func(v svdGorm) svdNative { return svdNative(v) })
		})
		t.Run(string(b.id)+"/orm tag", func(t *testing.T) {
			serverDefault(t, b, func(v svdNative) svdNative { return v })
		})
	}
}

func serverDefault[T any](t *testing.T, b liveDB, plain func(T) svdNative) {
	ctx := context.Background()
	t.Cleanup(func() { dropTables(t, b.db, "svd_rows") })
	for _, existing := range []bool{false, true} {
		dropTables(t, b.db, "svd_rows")
		if existing {
			if err := orm.AutoMigrate[svdFull](ctx, b.db); err != nil {
				t.Fatal(err)
			}
		}
		if err := orm.AutoMigrate[T](ctx, b.db); err != nil {
			t.Fatalf("existing table %v: %v", existing, err)
		}
		if diff, err := orm.Diff[T](ctx, b.db); err != nil || !diff.Empty() {
			t.Errorf("existing table %v: diff %+v, %v", existing, diff, err)
		}
		rows := orm.NewRepo[T](b.db)
		var v T
		if err := rows.Create(ctx, &v); err != nil {
			t.Fatalf("existing table %v: %v", existing, err)
		}
		read, err := rows.Get(ctx, plain(v).ID)
		if err != nil {
			t.Fatal(err)
		}
		day, at := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC), time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
		for _, got := range []svdNative{plain(v), plain(read)} {
			if !got.Since.Equal(day) || !got.At.Equal(at) {
				t.Errorf("existing table %v: times %v, %v", existing, got.Since, got.At)
			}
			if existing && (got.Code == nil || *got.Code != 7 || got.Label == nil || *got.Label != "none") || !existing && (got.Code != nil || got.Label != nil) {
				t.Errorf("existing table %v: code %v, label %v", existing, got.Code, got.Label)
			}
		}
	}
}
