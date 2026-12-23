package conformance_test

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type gaugeRow struct {
	ID    int64
	Label sql.NullString `orm:"label,type:varchar(50)"`
	Up    bool           `orm:"up"`
	Taken time.Time      `orm:"taken"`
}

func (gaugeRow) TableName() string { return "gauge_rows" }

// TestRawScalarAllBackends: Raw of a type that is no row struct reads a
// one-column result on every backend, and refuses a result of several columns.
func TestRawScalarAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "gauge_rows")
			t.Cleanup(func() { dropTables(t, db, "gauge_rows") })
			if err := orm.AutoMigrate[gaugeRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			for _, r := range []gaugeRow{{Label: sql.NullString{String: "a", Valid: true}, Up: true, Taken: at}, {Taken: at.Add(time.Hour)}} {
				if err := query.NewRepo[gaugeRow](db).Insert(ctx, &r); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := query.Raw[int64](ctx, db, "SELECT COUNT(*) FROM gauge_rows"); err != nil || !slices.Equal(n, []int64{2}) {
				t.Errorf("int64 = %v, %v; want [2]", n, err)
			}
			if up, err := query.Raw[bool](ctx, db, "SELECT up FROM gauge_rows ORDER BY id"); err != nil || !slices.Equal(up, []bool{true, false}) {
				t.Errorf("bool = %v, %v; want true, false", up, err)
			}
			labels, err := query.Raw[sql.NullString](ctx, db, "SELECT label FROM gauge_rows ORDER BY id")
			if err != nil || !slices.Equal(labels, []sql.NullString{{String: "a", Valid: true}, {}}) {
				t.Errorf("sql.NullString = %v, %v; want a and NULL", labels, err)
			}
			ptrs, err := query.Raw[*string](ctx, db, "SELECT label FROM gauge_rows ORDER BY id")
			if err != nil || len(ptrs) != 2 || ptrs[0] == nil || *ptrs[0] != "a" || ptrs[1] != nil {
				t.Errorf("*string = %v, %v; want a and nil", ptrs, err)
			}
			taken, err := query.Raw[time.Time](ctx, db, "SELECT taken FROM gauge_rows ORDER BY id")
			if err != nil || len(taken) != 2 || !taken[0].Equal(at) {
				t.Errorf("time.Time = %v, %v; want %v first", taken, err, at)
			}
			if _, err := query.Raw[string](ctx, db, "SELECT label FROM gauge_rows ORDER BY id"); err == nil {
				t.Error("NULL into a string: no error")
			}
			for _, where := range []string{"1 = 1", "1 = 0"} {
				if _, err := query.Raw[int64](ctx, db, "SELECT id, up FROM gauge_rows WHERE "+where); err == nil || !strings.Contains(err.Error(), "the result has 2") {
					t.Errorf("two columns where %s: %v; want an error naming their number", where, err)
				}
			}
		})
	}
}
