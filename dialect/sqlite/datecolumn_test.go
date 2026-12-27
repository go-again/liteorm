package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type dayRow struct {
	ID   int64        `orm:"id,pk,noauto"`
	Day  time.Time    `orm:"day,type:date"`
	Last sql.NullTime `orm:"last,type:DATE"`
	Wall *time.Time   `orm:"wall,type:date,tz:Asia/Tokyo"`
	At   time.Time    `orm:"at"`
}

func (dayRow) TableName() string { return "day_rows" }

// TestDateColumns: a field declared DATE is stored as the date its time shows, which SQLite's
// own functions and other programs read, and is found by it.
func TestDateColumns(t *testing.T) {
	local, remote := openSameFile(t)
	zoned, err := sqlite.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "zoned.db")+"?_timezone=America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = zoned.Close() })
	berlin := time.FixedZone("Berlin", 2*60*60)
	tokyoDay := time.Date(2024, 2, 28, 20, 0, 0, 0, time.UTC) // the 29th in Tokyo
	for name, db := range map[string]*liteorm.DB{"local": local, "remote": remote, "zoned": zoned} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS day_rows"); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[dayRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			midnight := time.Date(2024, 2, 29, 0, 0, 0, 0, berlin) // the 28th in UTC
			rows := []dayRow{
				{ID: 1, Day: midnight, Last: sql.NullTime{Time: midnight, Valid: true}, Wall: &tokyoDay, At: midnight},
				{ID: 2, Day: midnight.AddDate(0, 0, 1).Add(15 * time.Hour), At: midnight},
				{ID: 3},
			}
			if err := orm.NewRepo[dayRow](db).Create(ctx, &rows[0]); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[dayRow](db).InsertMany(ctx, rows[1:]); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, "INSERT INTO day_rows (id, day, at) VALUES (4, '2024-03-02', '2024-03-02 00:00:00')"); err != nil {
				t.Fatal(err)
			}
			texts := func(col string) []string {
				t.Helper()
				out, err := query.Raw[string](ctx, db, "SELECT COALESCE(date("+col+"), 'none') || ' ' || COALESCE(CAST("+col+" AS TEXT), 'NULL') FROM day_rows ORDER BY id")
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			check := func(when string) {
				t.Helper()
				if got, want := texts("day"), []string{"2024-02-29 2024-02-29", "2024-03-01 2024-03-01", "0001-01-01 0001-01-01", "2024-03-02 2024-03-02"}; !slices.Equal(got, want) {
					t.Errorf("%s: day holds %q, want %q", when, got, want)
				}
				if got, want := texts("last")[:2], []string{"2024-02-29 2024-02-29", "none NULL"}; !slices.Equal(got, want) {
					t.Errorf("%s: last holds %q, want %q", when, got, want)
				}
				if got := texts("wall")[0]; got != "2024-02-29 2024-02-29" {
					t.Errorf("%s: wall holds %q", when, got)
				}
			}
			check("written")

			read, err := orm.NewRepo[dayRow](db).OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"2024-02-29", "2024-03-01", "0001-01-01", "2024-03-02"} {
				if got := read[i].Day.Format(time.DateOnly); got != want {
					t.Errorf("row %d reads as %v, want %s", i+1, read[i].Day, want)
				}
				if err := orm.NewRepo[dayRow](db).Update(ctx, &read[i]); err != nil {
					t.Error(err)
				}
			}
			check("read and saved")

			day, id := query.Col[time.Time]("day"), query.Col[int64]("id")
			for what, c := range map[string]struct {
				p    query.Predicate
				want []int64
			}{
				"Eq of the value written": {day.Eq(midnight), []int64{1}},
				"Eq of the value read":    {day.Eq(read[3].Day), []int64{4}},
				"Eq at a time of day":     {day.Eq(time.Date(2024, 3, 1, 23, 0, 0, 0, time.UTC)), []int64{2}},
				"In":                      {day.In(read[0].Day, read[1].Day), []int64{1, 2}},
				"Ge":                      {day.Ge(read[1].Day), []int64{2, 4}},
				"Lt":                      {day.Lt(read[1].Day), []int64{1, 3}},
				"with a zone":             {query.Col[*time.Time]("wall").Eq(&tokyoDay), []int64{1}},
				"a TIMESTAMP":             {query.Col[time.Time]("at").Eq(midnight), []int64{1, 2}},
			} {
				got, err := query.Pluck(ctx, query.Select[dayRow](db).Filter(c.p).OrderBy(query.Asc(id)), id)
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("%s finds %v, %v; want %v", what, got, err, c.want)
				}
			}
		})
	}
}
