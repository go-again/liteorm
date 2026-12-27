package conformance_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type gpOffer struct {
	ID    int64
	Price float64         `gorm:"precision:10;scale:2;not null"`
	Part  float32         `gorm:"precision:6;scale:3"`
	Whole *float64        `gorm:"precision:4"`
	Null  sql.NullFloat64 `gorm:"precision:10;scale:2"`
	At    time.Time       `gorm:"precision:3"`
	Plain float64
	Count int64 `gorm:"precision:5"` // gorm ignores it here
}

func (gpOffer) TableName() string { return "gp_offers" }

// gpOld is the same table without the options.
type gpOld struct {
	ID    int64
	Price float64 `gorm:"not null"`
	Part  float32
	Whole *float64
	Null  sql.NullFloat64
	At    time.Time
	Plain float64
	Count int64
}

func (gpOld) TableName() string { return "gp_offers" }

// TestGormPrecision: precision: and scale: of a gorm tag give a float a decimal column, and a
// time one with that many digits, which round what is stored, as in gorm. SQLite has neither.
// A table that is there already keeps its columns.
func TestGormPrecision(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "gp_offers")
			t.Cleanup(func() { dropTables(t, b.db, "gp_offers") })
			if err := orm.AutoMigrate[gpOffer](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			rounds := b.id != conformance.BackendSQLite
			at, whole := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC), 12.5
			row := gpOffer{Price: 1.239, Part: 0.12345, Whole: &whole, Null: sql.NullFloat64{Float64: 7.777, Valid: true}, At: at, Plain: 1.239, Count: 1234567}
			if err := orm.NewRepo[gpOffer](b.db).Create(ctx, &row); err != nil {
				t.Fatal(err)
			}
			got, err := orm.NewRepo[gpOffer](b.db).Get(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := row
			if rounds {
				thirteen := 13.0
				want.Price, want.Part, want.Whole, want.Null.Float64, want.At = 1.24, 0.123, &thirteen, 7.78, at.Truncate(time.Millisecond)
			}
			if got.Price != want.Price || got.Part != want.Part || *got.Whole != *want.Whole || got.Null != want.Null || !got.At.Equal(want.At) || got.Plain != want.Plain || got.Count != want.Count {
				t.Errorf("read back %+v (whole %v), want %+v (whole %v)", got, *got.Whole, want, *want.Whole)
			}
			for name, p := range map[string]query.Predicate{
				"price": query.Col[float64]("price").Eq(want.Price),
				"null":  query.Col[float64]("null").Eq(want.Null.Float64),
				"at":    query.Col[time.Time]("at").Eq(want.At),
				"in":    query.Col[float64]("price").In(0.5, want.Price),
			} {
				if n, err := query.Select[gpOffer](b.db).Filter(p).Count(ctx); err != nil || n != 1 {
					t.Errorf("the condition on %s finds %d rows, %v; want 1", name, n, err)
				}
			}
			if ch, err := orm.Diff[gpOffer](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff of the new table: %+v, %v; want none", ch, err)
			}
			if _, err := query.Update[gpOffer](b.db).Set(query.Col[float64]("price").To(2.345)).Filter(query.Col[int64]("id").Eq(row.ID)).Returning(ctx); err != nil && !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("Returning: %v", err)
			}

			dropTables(t, b.db, "gp_offers")
			if err := orm.AutoMigrate[gpOld](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[gpOffer](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			old := gpOffer{Price: 1.239, Whole: &whole, At: at}
			if err := orm.NewRepo[gpOffer](b.db).Create(ctx, &old); err != nil {
				t.Fatal(err)
			}
			// Another text than above, whose plan Postgres has for the table that was dropped.
			if got, err = query.Select[gpOffer](b.db).Where("id = ? AND 1 = 1", old.ID).First(ctx); err != nil || got.Price != 1.239 || !got.At.Equal(at) {
				t.Errorf("in the table there was: %+v, %v; want the values unrounded", got, err)
			}
			ch, err := orm.Diff[gpOffer](ctx, b.db)
			t.Logf("Diff of the old table: %+v, %v", ch.Changed, err)
		})
	}
}
