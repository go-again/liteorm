package conformance_test

import (
	"context"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// clockValue is a struct no driver converts a date or time column into.
type clockValue struct{ Hour, Minute int }

type clockRow struct {
	ID int64
	At time.Time `orm:"at"`
}

func (clockRow) TableName() string { return "clock_rows" }

type clockValueRow struct {
	ID int64
	At clockValue `db:"at"`
}

func (clockValueRow) TableName() string { return "clock_rows" }

// TestStructColumnAllBackends: a column read into a plain struct field its tag
// names is never dropped: a raw read returns the driver's error, naming the
// column, and both front-ends refuse the model before any SQL.
func TestStructColumnAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "clock_rows")
			t.Cleanup(func() { dropTables(t, b.db, "clock_rows") })
			if err := orm.AutoMigrate[clockRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[clockRow](b.db).Insert(ctx, &clockRow{At: time.Unix(0, 0).UTC()}); err != nil {
				t.Fatal(err)
			}
			rows, err := query.Raw[clockValueRow](ctx, b.db, "SELECT id, at FROM clock_rows")
			if err == nil || !strings.Contains(err.Error(), "at") || !strings.Contains(err.Error(), "clockValue") {
				t.Errorf("Raw = %+v, %v; want an error naming the column and the type", rows, err)
			}
			checkUnstorable(ctx, t, b.db, o, clockValueRow{}, "At")
		})
	}
}

// TestStructResultFromJSONB: a result struct may have a field its driver scans
// itself: the Postgres one reads a jsonb column into a plain struct.
func TestStructResultFromJSONB(t *testing.T) {
	for _, b := range singleConnBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatJSONB) {
			continue
		}
		type result struct {
			At   clockValue  `db:"at"`
			None *clockValue `db:"none"`
		}
		got, err := query.Raw[result](t.Context(), b.db, `SELECT '{"Hour":7,"Minute":30}'::jsonb AS at, NULL::jsonb AS none`)
		if err != nil || len(got) != 1 || got[0].At != (clockValue{7, 30}) || got[0].None != nil {
			t.Errorf("%s: %+v, %v; want 7:30 and nil", b.id, got, err)
		}
	}
}
