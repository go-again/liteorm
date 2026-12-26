package postgres_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ownStamp is a time type of a program's own.
type ownStamp time.Time

func (s ownStamp) Value() (driver.Value, error) { return time.Time(s), nil }

func (s *ownStamp) Scan(src any) error {
	t, ok := src.(time.Time)
	if !ok {
		return errors.New("not a time")
	}
	*s = ownStamp(t)
	return nil
}

// locationEvent has a time in each Go type that fits a TIMESTAMP column, and one each in a
// TIMESTAMPTZ column and in a TIMESTAMP with a zone of its own.
type locationEvent struct {
	ID      int64            `orm:"id,pk,noauto"`
	At      time.Time        `orm:"at,type:timestamp"`
	Ptr     *time.Time       `orm:"ptr,type:timestamp"`
	Null    sql.NullTime     `orm:"null_at,type:timestamp"`
	Native  pgtype.Timestamp `orm:"native,type:timestamp"`
	Own     ownStamp         `orm:"own,type:timestamp"`
	Slots   []time.Time      `orm:"slots,type:timestamp[]"`
	Sent    time.Time        `orm:"sent"`
	Chicago time.Time        `orm:"chicago,tz:America/Chicago"`
	Updated time.Time        `orm:"updated,type:timestamp,autoupdatetime"`
}

func (locationEvent) TableName() string { return "pg_location_events" }

func newLocationEvent(id int64, at time.Time) locationEvent {
	return locationEvent{ID: id, At: at, Ptr: &at, Null: sql.NullTime{Time: at, Valid: true}, Native: pgtype.Timestamp{Time: at, Valid: true},
		Own: ownStamp(at), Slots: []time.Time{at, at}, Sent: at, Chicago: at, Updated: at}
}

// openWith opens the test database with a pgx query mode ("" for pgx's own).
func openWith(t *testing.T, mode string, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the live Postgres tests")
	}
	if mode != "" {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "default_query_exec_mode=" + mode
	}
	db, err := postgres.Open(t.Context(), dsn, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// eventText is what the server holds of an event's columns, but for the last one.
const eventText = `SELECT concat_ws(' ', at, ptr, null_at, native, own, slots[1], slots[2]), to_char(sent AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'), chicago::text
	FROM pg_location_events`

// TestTimestampLocation: a TIMESTAMP column holds the wall clock of any time in the location
// given, UTC without one, and reads back as the same instant, whichever way it is written and in each
// query mode of pgx; a TIMESTAMPTZ column holds the instant, and a column with a zone of
// its own the wall clock of that one.
func TestTimestampLocation(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	const utc, there, chicago = "2026-07-01 22:30:00", "2026-07-02 00:30:00", "2026-07-01 17:30:00"
	instant := time.Date(2026, 7, 1, 22, 30, 0, 0, time.UTC)
	tokyo := instant.In(time.FixedZone("Tokyo", 9*60*60))
	for _, mode := range []string{"", "cache_describe", "describe_exec", "exec", "simple_protocol"} {
		for name, c := range map[string]struct {
			opts []liteorm.Option
			loc  *time.Location
			wall string
		}{
			"default": {nil, time.UTC, utc},
			"nil":     {[]liteorm.Option{postgres.WithTimestampLocation(nil)}, time.UTC, utc},
			"Berlin":  {[]liteorm.Option{postgres.WithTimestampLocation(tokyo.Location()), postgres.WithTimestampLocation(berlin)}, berlin, there}, // the last one counts
		} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				ctx := t.Context()
				loc, wall := c.loc, c.wall
				db := openWith(t, mode, append(c.opts, liteorm.WithClock(func() time.Time { return tokyo }))...)
				drop := func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS pg_location_events") }
				drop()
				defer drop()
				if err := orm.AutoMigrate[locationEvent](ctx, db); err != nil {
					t.Fatal(err)
				}
				events, bulk := orm.NewRepo[locationEvent](db), query.NewRepo[locationEvent](db)
				at := query.Col[time.Time]("at")

				one := newLocationEvent(1, tokyo)
				if err := events.Create(ctx, &one); err != nil {
					t.Fatal(err)
				}
				// Copied, updated, upserted, in a savepoint, on a pinned connection.
				if err := bulk.InsertMany(ctx, []locationEvent{newLocationEvent(2, tokyo), newLocationEvent(3, instant)}); err != nil {
					t.Fatal(err)
				}
				two := newLocationEvent(2, tokyo)
				if err := events.Update(ctx, &two); err != nil {
					t.Fatal(err)
				}
				three := newLocationEvent(3, tokyo)
				if err := events.Upsert(ctx, &three, query.OnConflict("id").Set(at.ToExpr("?", at.Proposed()))); err != nil {
					t.Fatal(err)
				}
				if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error {
						four := newLocationEvent(4, time.Time{})
						if err := orm.NewRepo[locationEvent](tx).Create(ctx, &four); err != nil {
							return err
						}
						_, err := tx.ExecContext(ctx, `UPDATE pg_location_events SET at = $1, ptr = $1, null_at = $2, native = $3, own = $4,
							slots = $5, sent = $6, chicago = chicago + interval '0' WHERE id = 4`,
							tokyo, sql.NullTime{Time: tokyo, Valid: true}, pgtype.Timestamp{Time: tokyo, Valid: true}, ownStamp(tokyo), []time.Time{tokyo, tokyo}, tokyo)
						return err
					})
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "UPDATE pg_location_events SET chicago = (SELECT chicago FROM pg_location_events WHERE id = 1) WHERE id = 4"); err != nil {
					t.Fatal(err)
				}
				if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
					return query.NewRepo[locationEvent](p).InsertMany(ctx, []locationEvent{newLocationEvent(5, tokyo)})
				}); err != nil {
					t.Fatal(err)
				}

				rows, err := db.QueryContext(ctx, eventText)
				if err != nil {
					t.Fatal(err)
				}
				n := 0
				for ; rows.Next(); n++ {
					var got [3]string
					if err := rows.Scan(&got[0], &got[1], &got[2]); err != nil {
						t.Fatal(err)
					}
					if want := [3]string{strings.TrimSpace(strings.Repeat(wall+" ", 7)), utc, chicago}; got != want {
						t.Errorf("stored\n%q, want\n%q", got, want)
					}
				}
				if err := errors.Join(rows.Err(), rows.Close()); err != nil || n != 5 {
					t.Fatalf("%d rows, %v; want 5", n, err)
				}

				all, err := query.Select[locationEvent](db).All(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range all {
					for what, got := range map[string]time.Time{"at": e.At, "ptr": *e.Ptr, "null": e.Null.Time, "native": e.Native.Time, "own": time.Time(e.Own),
						"slots": e.Slots[1], "sent": e.Sent, "chicago": e.Chicago} {
						if !got.Equal(instant) {
							t.Errorf("row %d: %s reads as %v, want %v", e.ID, what, got, instant)
						}
						if zoned := what == "sent" || what == "chicago"; !zoned && got.Location() != loc {
							t.Errorf("row %d: %s reads in %v, want %v", e.ID, what, got.Location(), loc)
						}
					}
				}

				// Compared, in any zone, by the builder and in SQL of the caller.
				q := func() *query.SelectBuilder[locationEvent] { return query.Select[locationEvent](db) }
				for _, given := range []time.Time{instant, tokyo} {
					for what, q := range map[string]*query.SelectBuilder[locationEvent]{
						"Eq":     q().Filter(at.Eq(given)),
						"In":     q().Filter(at.In(given)),
						"Le":     q().Filter(at.Le(given), at.Ge(given)),
						"raw":    q().Where("at = ? AND native = ? AND own = ?", given, pgtype.Timestamp{Time: given, Valid: true}, ownStamp(given)),
						"any":    q().Where("at = ANY(?)", []time.Time{given}),
						"sent":   q().Filter(query.Col[time.Time]("sent").Eq(given)),
						"zoned":  q().Filter(query.Col[time.Time]("chicago").Eq(given)),
						"both":   q().Where("sent = ? AND at = ?", given, given),
						"native": q().Where("sent = ? AND at = ?", pgtype.Timestamptz{Time: given, Valid: true}, &pgtype.Timestamp{Time: given, Valid: true}),
						"offset": q().Where("at = ?", pgtype.Timestamptz{Time: given, Valid: true}),
						"a null": q().Where("at = ? OR at = ?", (*time.Time)(nil), &given),
					} {
						if n, err := q.Count(ctx); err != nil || n != 5 {
							t.Errorf("%s(%v) finds %d rows, %v; want 5", what, given, n, err)
						}
					}
					if n, err := q().Filter(at.Gt(given)).Count(ctx); err != nil || n != 0 {
						t.Errorf("Gt(%v) finds %d rows, %v; want 0", given, n, err)
					}
				}

				// Read without a model.
				var first time.Time
				var got any
				var ptr *time.Time
				span := pgtype.Range[pgtype.Timestamp]{Lower: pgtype.Timestamp{Time: tokyo, Valid: true}, LowerType: pgtype.Inclusive, UpperType: pgtype.Unbounded, Valid: true}
				var spanBack pgtype.Range[pgtype.Timestamp]
				var spanText string
				if err := db.QueryRowContext(ctx, "SELECT min(at), max(at), NULL::timestamp, $1::tsrange, $1::tsrange::text FROM pg_location_events", span).
					Scan(&first, &got, &ptr, &spanBack, &spanText); err != nil {
					t.Fatal(err)
				}
				if last, ok := got.(time.Time); !ok || !first.Equal(instant) || !last.Equal(instant) || ptr != nil {
					t.Errorf("min, max, NULL = %v, %v, %v; want %v twice and nil", first, got, ptr, instant)
				}
				if !spanBack.Lower.Time.Equal(instant) || spanText != `["`+wall+`",)` {
					t.Errorf("the range is %s and reads as %v; want it from %s", spanText, spanBack.Lower.Time, wall)
				}

				// The zero time and the infinities stay themselves.
				if _, err := db.ExecContext(ctx, "UPDATE pg_location_events SET at = $1, native = $2, own = $1", time.Time{}, pgtype.Timestamp{InfinityModifier: pgtype.Infinity, Valid: true}); err != nil {
					t.Fatal(err)
				}
				var text string
				if err := db.QueryRowContext(ctx, "SELECT concat_ws(' ', at, native) FROM pg_location_events WHERE id = 1").Scan(&text); err != nil || text != "0001-01-01 00:00:00 infinity" {
					t.Errorf("stored %q, %v", text, err)
				}
				zero, err := events.Get(ctx, 1)
				if err != nil || !zero.At.IsZero() || !time.Time(zero.Own).IsZero() || zero.Native.InfinityModifier != pgtype.Infinity {
					t.Errorf("read %v, %v and %+v, %v; want the zero time and infinity", zero.At, time.Time(zero.Own), zero.Native, err)
				}
			})
		}
	}
}

// TestTimestampDefaultKeepsOtherTypes: the zone of TIMESTAMP columns is no matter of the
// other types. A DATE takes the date a time shows in Go, but in the query modes in which
// the server doesn't tell the type it takes the one in the zone of TIMESTAMP columns.
func TestTimestampDefaultKeepsOtherTypes(t *testing.T) {
	tokyo := time.Date(2026, 7, 2, 7, 30, 0, 0, time.FixedZone("Tokyo", 9*60*60))
	for mode, date := range map[string]string{"": "2026-07-02", "cache_describe": "2026-07-02", "exec": "2026-07-01", "simple_protocol": "2026-07-01"} {
		for _, zone := range []string{"UTC", "America/New_York"} { // of the session
			t.Run(mode+"/"+zone, func(t *testing.T) {
				db := openWith(t, mode)
				if err := db.RunPinned(t.Context(), func(p *liteorm.DB) error {
					if _, err := p.ExecContext(t.Context(), "SET TimeZone = '"+zone+"'"); err != nil {
						return err
					}
					var instant, inArray, inRange bool
					var day, text string
					var back time.Time
					err := p.QueryRowContext(t.Context(), `SELECT $1::timestamptz = '2026-07-01 22:30:00+00', ($2::timestamptz[])[1] = '2026-07-01 22:30:00+00',
						lower($3::tstzrange) = '2026-07-01 22:30:00+00', $1::timestamptz, $4::date::text, $5::text`,
						tokyo, []time.Time{tokyo}, pgtype.Range[pgtype.Timestamptz]{Lower: pgtype.Timestamptz{Time: tokyo, Valid: true}, LowerType: pgtype.Inclusive, UpperType: pgtype.Unbounded, Valid: true},
						tokyo, "2026-07-02 07:30:00").Scan(&instant, &inArray, &inRange, &back, &day, &text)
					if err != nil {
						return err
					}
					if !instant || !inArray || !inRange || !back.Equal(tokyo) || day != date || text != "2026-07-02 07:30:00" {
						t.Errorf("timestamptz %v, array %v, range %v, back %v, date %s (want %s), string %s", instant, inArray, inRange, back, day, date, text)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// berlinStamp is a time type that corrects the zone of a TIMESTAMP column itself: it gives
// the driver Berlin's wall clock, and takes a time that comes in UTC for one.
type berlinStamp time.Time

var berlin = time.FixedZone("Berlin", 2*60*60)

func (s berlinStamp) Value() (driver.Value, error) { return time.Time(s).In(berlin), nil }

func (s *berlinStamp) Scan(src any) error {
	t, ok := src.(time.Time)
	if !ok {
		return errors.New("not a time")
	}
	if t.Location() == time.UTC {
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), berlin)
	}
	*s = berlinStamp(t)
	return nil
}

// TestTimestampOfCorrectingType: a type that corrects the zone itself keeps the instant when
// the option names the zone it assumes.
func TestTimestampOfCorrectingType(t *testing.T) {
	type stamped struct {
		ID int64       `orm:"id,pk,noauto"`
		At berlinStamp `orm:"at,type:timestamp"`
	}
	at := time.Date(2026, 7, 1, 22, 30, 0, 0, time.UTC)
	for _, mode := range []string{"", "exec", "simple_protocol"} {
		t.Run(mode, func(t *testing.T) {
			ctx, db := t.Context(), openWith(t, mode, postgres.WithTimestampLocation(berlin))
			table := orm.NewRepo[stamped](db)
			drop := func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS stamped") }
			drop()
			defer drop()
			if err := orm.AutoMigrate[stamped](ctx, db); err != nil {
				t.Fatal(err)
			}
			if err := table.Create(ctx, &stamped{ID: 1, At: berlinStamp(at)}); err != nil {
				t.Fatal(err)
			}
			row, err := table.Filter(query.Col[berlinStamp]("at").Eq(berlinStamp(at))).First(ctx)
			if err != nil || !time.Time(row.At).Equal(at) {
				t.Errorf("read %v, %v; want %v", time.Time(row.At), err, at)
			}
			var text string
			if err := db.QueryRowContext(ctx, "SELECT at::text FROM stamped").Scan(&text); err != nil || text != "2026-07-02 00:30:00" {
				t.Errorf("stored %s, %v", text, err)
			}
		})
	}
}

// TestTimestampLocationAfterConnect: the option keeps the configuration's own hook, which
// runs after it and can replace what it set.
func TestTimestampLocationAfterConnect(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the live Postgres tests")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		for _, oid := range []uint32{pgtype.TimestampOID, pgtype.TimestampArrayOID} {
			typ, _ := c.TypeMap().TypeForOID(oid)
			seen = append(seen, typ.Name)
		}
		return nil
	}
	loc := time.FixedZone("plus2", 2*60*60)
	db, err := postgres.OpenConfig(t.Context(), cfg, postgres.WithTimestampLocation(loc))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if !slices.Contains(seen, "_timestamp") {
		t.Errorf("the configuration's hook saw %v", seen)
	}
	var back time.Time
	if err := db.QueryRowContext(t.Context(), "SELECT '2026-07-02 07:30:00'::timestamp").Scan(&back); err != nil || !back.Equal(time.Date(2026, 7, 2, 5, 30, 0, 0, time.UTC)) {
		t.Errorf("read %v, %v", back, err)
	}
}

// TestTimestampLocationOtherHandle: the option can't apply to a handle of another backend.
func TestTimestampLocationOtherHandle(t *testing.T) {
	var buf bytes.Buffer
	liteorm.New(nil, sqlgen.Postgres, liteorm.WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), postgres.WithTimestampLocation(time.UTC))
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "WithTimestampLocation") {
		t.Errorf("log = %q, want a warning naming WithTimestampLocation", buf.String())
	}
}
