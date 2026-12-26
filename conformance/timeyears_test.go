package conformance_test

import (
	"errors"
	"os"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type yearRow struct {
	ID   int64      `orm:"id,pk,noauto"`
	At   time.Time  `orm:"at"`
	Ptr  *time.Time `orm:"ptr"`
	Wall *time.Time `orm:"wall,tz:Asia/Tokyo"`
}

func (yearRow) TableName() string { return "year_rows" }

// TestTimeYears: a time in a year that a database can't store is refused by every write or
// comes back as it was. The first and the last year that all of them store do.
func TestTimeYears(t *testing.T) {
	ctx := t.Context()
	first, last := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS year_rows") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[yearRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo, at := orm.NewRepo[yearRow](b.db), query.Col[time.Time]("at")
			writes := map[string]func(v time.Time) error{
				"Create": func(v time.Time) error { return repo.Create(ctx, &yearRow{ID: 1, At: v}) },
				"pointer": func(v time.Time) error {
					return repo.Create(ctx, &yearRow{ID: 1, At: v, Ptr: &v})
				},
				"InsertMany": func(v time.Time) error {
					return query.NewRepo[yearRow](b.db).InsertMany(ctx, []yearRow{{ID: 1, At: v}, {ID: 2, At: last}})
				},
				"Upsert": func(v time.Time) error {
					return repo.Upsert(ctx, &yearRow{ID: 1, At: v}, query.OnConflict("id"))
				},
				"Update": func(v time.Time) error {
					if err := repo.Create(ctx, &yearRow{ID: 1, At: last}); err != nil {
						return err
					}
					_, err := query.Update[yearRow](b.db).Set(at.To(v)).Where("id = ?", 1).Exec(ctx)
					return err
				},
			}
			for name, write := range writes {
				for _, v := range []time.Time{
					first, last, first.Add(-time.Hour), time.Date(1, 1, 1, 0, 0, 0, 0, time.FixedZone("", 7200)),
					time.Date(-1, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
				} {
					execAll(t, b.db, "DELETE FROM year_rows")
					if err := write(v); err != nil {
						if v.Equal(first) || v.Equal(last) {
							t.Errorf("%s of %v: %v", name, v, err)
						}
						continue
					}
					if got, err := repo.Get(ctx, 1); err != nil || !got.At.Equal(v) || got.Ptr != nil && !got.Ptr.Equal(v) {
						t.Errorf("%s of %v reads %v, %v", name, v, got.At, err)
					}
				}
			}
			execAll(t, b.db, "DELETE FROM year_rows")
			wall := time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", 9*3600))
			if err := repo.Create(ctx, &yearRow{ID: 1, At: last, Wall: &wall}); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, 1); err != nil || got.Wall == nil || !got.Wall.Equal(wall) {
				t.Errorf("the last evening in the zone of a tz option reads %v, %v", got.Wall, err)
			}
			// A bound no row reaches gives every row, or an error, but never no row.
			n, err := repo.Filter(at.Lt(time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC))).Count(ctx)
			if err == nil && n != 1 || b.id == "sqlite" && !errors.Is(err, liteorm.ErrInvalidArgument) {
				t.Errorf("rows before the year 20000: %d, %v", n, err)
			}
		})
	}
}

type dayTimeRow struct {
	ID   int64      `orm:"id,pk,noauto"`
	At   time.Time  `orm:"at,type:time"`
	Ptr  *time.Time `orm:"ptr,type:time"`
	Wall *time.Time `orm:"wall,type:time,tz:Asia/Tokyo"`
}

func (dayTimeRow) TableName() string { return "day_time_rows" }

type untypedDayTimeRow struct {
	ID int64     `orm:"id,pk,noauto"`
	At time.Time `orm:"at"`
}

func (untypedDayTimeRow) TableName() string { return "day_time_rows" }

// TestMSSQLTimeOfDayYear: a time of day that time.Parse read, which is in the year 0, is
// stored in a TIME column. Without the type in the tag it is refused, as midnight would be
// stored.
func TestMSSQLTimeOfDayYear(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run")
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	clock, err := time.Parse("15:04", "15:04")
	if err != nil {
		t.Fatal(err)
	}
	wall, err := time.ParseInLocation("15:04", "03:04", tokyo)
	if err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string][]liteorm.Option{"UTC": nil, "location": {mssql.WithLocation(tokyo)}} {
		t.Run(name, func(t *testing.T) {
			at := clock
			if opts != nil {
				at = time.Date(0, 1, 1, 15, 4, 0, 0, tokyo)
			}
			db, err := mssql.Open(ctx, dsn, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			execAll(t, db, "DROP TABLE IF EXISTS day_time_rows")
			defer execAll(t, db, "DROP TABLE IF EXISTS day_time_rows")
			if err := orm.AutoMigrate[dayTimeRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo, col := orm.NewRepo[dayTimeRow](db), query.Col[time.Time]("at")
			for name, write := range map[string]func() error{
				"Create": func() error { return repo.Create(ctx, &dayTimeRow{ID: 1, At: at, Ptr: &at, Wall: &wall}) },
				"Upsert": func() error {
					return repo.Upsert(ctx, &dayTimeRow{ID: 1, At: at, Ptr: &at, Wall: &wall}, query.OnConflict("id"))
				},
				"Update": func() error {
					noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
					if err := repo.Create(ctx, &dayTimeRow{ID: 1, At: noon, Ptr: &noon, Wall: &noon}); err != nil {
						return err
					}
					_, err := query.Update[dayTimeRow](db).Set(col.To(at), query.Col[time.Time]("ptr").To(at), query.Col[time.Time]("wall").To(wall)).Where("id = ?", 1).Exec(ctx)
					return err
				},
			} {
				execAll(t, db, "DELETE FROM day_time_rows")
				if err := write(); err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				var got string
				if err := db.QueryRowContext(ctx, "SELECT CONCAT(CONVERT(CHAR(5), at, 108), ' ', CONVERT(CHAR(5), ptr, 108), ' ', CONVERT(CHAR(5), wall, 108)) FROM day_time_rows").Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != "15:04 15:04 03:04" {
					t.Errorf("%s stored %s", name, got)
				}
			}

			execAll(t, db, "DROP TABLE day_time_rows", "CREATE TABLE day_time_rows (id BIGINT PRIMARY KEY, at TIME NOT NULL)")
			plain := query.NewRepo[untypedDayTimeRow](db)
			if err := plain.Insert(ctx, &untypedDayTimeRow{ID: 1, At: at}); !errors.Is(err, liteorm.ErrInvalidArgument) {
				t.Errorf("a field without the type: %v", err)
			}
			if err := plain.Insert(ctx, &untypedDayTimeRow{ID: 1, At: time.Date(2026, 1, 1, 15, 4, 0, 0, at.Location())}); err != nil {
				t.Errorf("a field without the type, this year: %v", err)
			}
		})
	}
}

// TestSQLiteYearZero: SQLite stores the year 0 of a parsed time of day and reads it back, by
// the zone of the column where the field has one.
func TestSQLiteYearZero(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := orm.AutoMigrate[yearRow](ctx, db); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(0, 1, 1, 15, 4, 0, 0, time.UTC)
	wall := time.Date(0, 1, 1, 1, 0, 0, 0, time.FixedZone("", 2*3600)) // in Tokyo still in the year 0
	repo := orm.NewRepo[yearRow](db)
	if err := repo.Create(ctx, &yearRow{ID: 1, At: clock, Ptr: &clock, Wall: &wall}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, 1)
	if err != nil || !got.At.Equal(clock) || !got.Ptr.Equal(clock) || !got.Wall.Equal(wall) {
		t.Errorf("read %+v, %v", got, err)
	}
	if err := repo.Create(ctx, &yearRow{ID: 2, At: wall}); !errors.Is(err, liteorm.ErrInvalidArgument) {
		t.Errorf("a time in the year -1 in UTC: %v", err)
	}
}
