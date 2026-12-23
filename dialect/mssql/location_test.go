package mssql_test

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type locationEvent struct {
	ID   int64        `orm:"id,pk,autoincrement:false"`
	D1   time.Time    `orm:"d1"`
	D2   time.Time    `orm:"d2"`
	Null sql.NullTime `orm:"small"`
	Ptr  *time.Time   `orm:"day"`
	Off  time.Time    `orm:"sent"`
}

func (locationEvent) TableName() string { return "location_events" }

const createLocationEvents = `CREATE TABLE location_events (id bigint PRIMARY KEY, d1 datetime NOT NULL,
	d2 datetime2 NOT NULL, small smalldatetime NULL, day date NULL, sent datetimeoffset NOT NULL)`

// openIn opens the live database with a location_events table and opts.
func openIn(t *testing.T, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	db, err := mssql.Open(t.Context(), liveDSN(t), opts...)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(stmt string) {
		if _, err := db.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	const drop = "DROP TABLE IF EXISTS location_events"
	exec(drop)
	exec(createLocationEvents)
	t.Cleanup(func() {
		sqlDB, _ := mssql.SQLDB(db)
		if _, err := sqlDB.Exec(drop); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	return db
}

// TestWithLocation_Live: with a location, a zone-less column holds a time's wall
// clock there and reads back as the same instant, whichever way it is written; a
// datetimeoffset column holds the instant. Without one, the columns hold UTC.
func TestWithLocation_Live(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	at := time.Date(2026, 12, 23, 2, 30, 0, 0, time.UTC) // the evening of the 22nd in New York
	for name, c := range map[string]struct {
		opts      []liteorm.Option
		loc       *time.Location
		wall, day string
	}{
		"default":  {nil, time.UTC, "2026-12-23T02:30:00", "2026-12-23"},
		"new york": {[]liteorm.Option{mssql.WithLocation(ny)}, ny, "2026-12-22T21:30:00", "2026-12-22"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := openIn(t, c.opts...)
			event := func(id int64) locationEvent {
				return locationEvent{ID: id, D1: at, D2: at, Null: sql.NullTime{Time: at, Valid: true}, Ptr: &at, Off: at}
			}
			one := event(1)
			if err := orm.NewRepo[locationEvent](db).Create(ctx, &one); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[locationEvent](db)
			if err := repo.InsertMany(ctx, []locationEvent{event(2), event(3)}); err != nil {
				t.Fatal(err)
			}
			three := event(3)
			if err := repo.Upsert(ctx, &three, query.OnConflict("id").DoUpdate("d1", "d2", "small", "day", "sent")); err != nil {
				t.Fatal(err)
			}
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO location_events (id, d1, d2, small, day, sent) SELECT 4, @p1, @p1, @p1, @p1, @p1", at)
				if err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, "UPDATE location_events SET d1 = @p1, sent = @p1 WHERE id = 4", at)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			// What the server holds, read as text.
			sqlDB, _ := mssql.SQLDB(db)
			rows, err := sqlDB.QueryContext(ctx, `SELECT CONVERT(varchar(19), d1, 126), CONVERT(varchar(19), d2, 126), CONVERT(varchar(19), small, 126),
				CONVERT(varchar(10), day, 23), CONVERT(varchar(19), SWITCHOFFSET(sent, 0), 126) FROM location_events`)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			n := 0
			for ; rows.Next(); n++ {
				var got [5]string
				if err := rows.Scan(&got[0], &got[1], &got[2], &got[3], &got[4]); err != nil {
					t.Fatal(err)
				}
				if want := [5]string{c.wall, c.wall, c.wall, c.day, "2026-12-23T02:30:00"}; got != want {
					t.Errorf("stored %v, want %v", got, want)
				}
			}
			if n != 4 {
				t.Fatalf("%d rows, want 4", n)
			}

			got, err := query.Select[locationEvent](db).All(ctx)
			if err != nil || len(got) != 4 {
				t.Fatalf("read %d rows, %v; want 4", len(got), err)
			}
			for _, e := range got {
				if !e.D1.Equal(at) || !e.D2.Equal(at) || !e.Null.Valid || !e.Null.Time.Equal(at) || !e.Off.Equal(at) {
					t.Errorf("row %d = %+v, want %v in every column", e.ID, e, at)
				}
				if e.D1.Location() != c.loc {
					t.Errorf("row %d: a datetime reads in %v, want %v", e.ID, e.D1.Location(), c.loc)
				}
				if e.Ptr == nil || e.Ptr.Format("2006-01-02 15:04") != c.day+" 00:00" {
					t.Errorf("row %d: a date reads as %v, want midnight of %s", e.ID, e.Ptr, c.day)
				}
			}

			// Comparisons, by a time in any zone.
			for _, given := range []time.Time{at, at.In(ny)} {
				for _, col := range []string{"d1", "d2", "small"} {
					when := query.Col[time.Time](col)
					for what, p := range map[string]query.Predicate{
						"Eq": when.Eq(given), "Ge": when.Ge(given), "Le": when.Le(given),
						"In": when.In(given), "Not Ne": query.Not(when.Ne(given)),
					} {
						if n, err := query.Select[locationEvent](db).Filter(p).Count(ctx); err != nil || n != 4 {
							t.Errorf("%s %s(%v) matches %d rows, %v; want 4", col, what, given, n, err)
						}
					}
					if n, err := query.Select[locationEvent](db).Filter(when.Gt(given)).Count(ctx); err != nil || n != 0 {
						t.Errorf("%s Gt(%v) matches %d rows, %v; want 0", col, given, n, err)
					}
				}
				off := query.Col[mssqldriver.DateTimeOffset]("sent")
				if n, err := query.Select[locationEvent](db).Filter(off.Eq(mssqldriver.DateTimeOffset(given))).Count(ctx); err != nil || n != 4 {
					t.Errorf("off Eq(DateTimeOffset(%v)) matches %d rows, %v; want 4", given, n, err)
				}
			}
			type values struct{ Param, Off, Null any }
			var v values
			if err := db.QueryRowContext(ctx, "SELECT @p1, sent, CAST(NULL AS datetime) FROM location_events WHERE id = 1", at).Scan(&v.Param, &v.Off, &v.Null); err != nil {
				t.Fatal(err)
			}
			if p, ok := v.Param.(time.Time); !ok || !p.Equal(at) {
				t.Errorf("a selected argument = %v, want %v", v.Param, at)
			}
			if o, ok := v.Off.(time.Time); !ok || !o.Equal(at) || v.Null != nil {
				t.Errorf("off, NULL = %v, %v; want %v, nil", v.Off, v.Null, at)
			}
		})
	}
}

// TestWithLocationZeroTime_Live: the zero time is stored as 0001-01-01 00:00:00
// and reads back as the zero time on either side of UTC, as does a time of day.
func TestWithLocationZeroTime_Live(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Asia/Tokyo"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skip(err)
		}
		db, err := mssql.Open(t.Context(), liveDSN(t), mssql.WithLocation(loc))
		if err != nil {
			t.Fatal(err)
		}
		noon := time.Date(1, 1, 1, 12, 0, 0, 0, loc)
		var stored string
		var zero, day time.Time
		err = db.QueryRowContext(t.Context(), `DECLARE @t TABLE (z datetime2, d time);
			INSERT INTO @t VALUES (@p1, @p2); SELECT CONVERT(varchar(19), z, 126), z, d FROM @t WHERE z = @p1`,
			time.Time{}, noon).Scan(&stored, &zero, &day)
		_ = db.Close()
		if err != nil || stored != "0001-01-01T00:00:00" || !zero.IsZero() || !day.Equal(noon) {
			t.Errorf("%s: stored %q, read %v and %v, %v; want the zero time and noon", zone, stored, zero, day, err)
		}
	}
}

// TestWithLocationPinned_Live: a pinned connection and its transactions use the
// location too.
func TestWithLocationPinned_Live(t *testing.T) {
	tokyo := time.FixedZone("tokyo", 9*3600)
	db := openIn(t, mssql.WithLocation(tokyo))
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	var got []string
	err := db.RunPinned(t.Context(), func(p *liteorm.DB) error {
		return liteorm.Transaction(t.Context(), p, func(tx *liteorm.BoundTx) error {
			var wall string
			var back time.Time
			err := tx.QueryRowContext(t.Context(), "SELECT CONVERT(varchar(19), @p1, 126), CAST(@p1 AS datetime)", at).Scan(&wall, &back)
			got = append(got, wall, back.UTC().Format(time.RFC3339))
			return err
		})
	})
	if want := []string{"2026-01-02T12:00:00", "2026-01-02T03:00:00Z"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
}
