package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The per-column zone scenarios: a field with a tz option keeps its column in
// the wall clock of that zone and holds the instant, whatever zone the other
// columns of the database are in.

// ZonedVenue has many ZonedEvents.
type ZonedVenue struct {
	ID     int64
	Name   string       `orm:"name,type:varchar(40)"`
	Events []ZonedEvent `orm:"fk:venue_id"`
}

func (ZonedVenue) TableName() string { return "zoned_venues" }

// ZonedEvent has a plain time (Logged) beside a zoned field of each type.
type ZonedEvent struct {
	ID        int64
	VenueID   int64        `orm:"venue_id"`
	Name      string       `orm:"name,type:varchar(40),unique"`
	Starts    time.Time    `orm:"starts,tz:America/Chicago"`
	Ends      *time.Time   `orm:"ends,tz:Europe/Berlin"`
	Reminded  sql.NullTime `orm:"reminded,tz:Asia/Kolkata"`
	Logged    time.Time    `orm:"logged"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete,tz:America/Chicago"`
}

func (ZonedEvent) TableName() string { return "zoned_events" }

// ZonedLegacy maps the table of another application, whose columns are of an
// older type where the backend has one.
type ZonedLegacy struct {
	ID     int64      `gorm:"primaryKey;autoIncrement:false"`
	Starts time.Time  `gorm:"column:starts;type:datetime;tz:America/Chicago"`
	Ends   *time.Time `gorm:"column:ends;type:datetime;tz:Europe/Berlin"`
}

func (ZonedLegacy) TableName() string { return "zoned_legacy" }

// wallText selects a time column as the server holds it, to the second.
func wallText(id conformance.BackendID, col string) string {
	switch id {
	case conformance.BackendPostgres:
		return "to_char(" + col + ", 'YYYY-MM-DD HH24:MI:SS')"
	case conformance.BackendMySQL, conformance.BackendMariaDB:
		return "DATE_FORMAT(" + col + ", '%Y-%m-%d %H:%i:%s')"
	case conformance.BackendMSSQL:
		return "CONVERT(varchar(19), " + col + ", 120)"
	}
	return "substr(CAST(" + col + " AS TEXT), 1, 19)"
}

// zonedAt is the evening of the first in Chicago and the second in Berlin and
// Kolkata.
var zonedAt = time.Date(2026, 7, 2, 3, 30, 0, 0, time.UTC)

const zonedStarts, zonedEnds, zonedReminded = "2026-07-01 22:30:00", "2026-07-02 05:30:00", "2026-07-02 09:00:00"

func newZonedEvent(name string) ZonedEvent {
	at := zonedAt
	return ZonedEvent{VenueID: 1, Name: name, Starts: at, Ends: &at, Reminded: sql.NullTime{Time: at, Valid: true}, Logged: at}
}

// checkZoned reports an event that does not hold zonedAt in every field.
func checkZoned(t *testing.T, how string, e ZonedEvent) {
	t.Helper()
	if !e.Starts.Equal(zonedAt) || e.Starts.Location().String() != "America/Chicago" || e.Ends == nil || !e.Ends.Equal(zonedAt) ||
		!e.Reminded.Valid || !e.Reminded.Time.Equal(zonedAt) || !e.Logged.Equal(zonedAt) {
		t.Errorf("%s: read Starts %v, Ends %v, Reminded %v, Logged %v; want %v in each", how, e.Starts, e.Ends, e.Reminded, e.Logged, zonedAt)
	}
}

// TestColumnZoneAllBackends: the scenarios on every backend.
func TestColumnZoneAllBackends(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) { columnZoneScenarios(t, b) })
	}
}

// TestColumnZoneWithDatabaseZone: the zone of a field holds beside a database
// whose other columns are in a zone of their own.
func TestColumnZoneWithDatabaseZone(t *testing.T) {
	t.Run(string(conformance.BackendSQLite), func(t *testing.T) {
		db, err := sqlite.Open(t.Context(), "file:"+filepath.Join(t.TempDir(), "zone.db")+"?_timezone=Asia/Tokyo")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		columnZoneScenarios(t, liveDB{conformance.BackendSQLite, db})
	})
	for id, env := range map[conformance.BackendID]string{conformance.BackendMySQL: "LITEORM_MYSQL_DSN", conformance.BackendMariaDB: "LITEORM_MARIADB_DSN"} {
		if dsn := os.Getenv(env); dsn != "" {
			for _, opt := range []string{"loc=Asia%2FTokyo", "loc=Asia%2FTokyo&interpolateParams=true"} {
				t.Run(string(id)+"/"+opt, func(t *testing.T) {
					columnZoneScenarios(t, liveDB{id, openMySQLServer(t, withDSNOption(dsn, opt))})
				})
			}
		}
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if dsn := os.Getenv("LITEORM_PG_DSN"); dsn != "" {
		for _, mode := range []string{"cache_statement", "exec", "simple_protocol"} {
			for name, opts := range map[string][]liteorm.Option{"default": nil, "Tokyo": {postgres.WithTimestampLocation(tokyo)}} {
				t.Run(string(conformance.BackendPostgres)+"/"+mode+"/"+name, func(t *testing.T) {
					db, err := postgres.Open(t.Context(), withDSNOption(dsn, "default_query_exec_mode="+mode), opts...)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = db.Close() })
					columnZoneScenarios(t, liveDB{conformance.BackendPostgres, db})
				})
			}
		}
	}
	if dsn := os.Getenv("LITEORM_MSSQL_DSN"); dsn != "" {
		t.Run(string(conformance.BackendMSSQL), func(t *testing.T) {
			db, err := mssql.Open(t.Context(), dsn, mssql.WithLocation(tokyo))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			columnZoneScenarios(t, liveDB{conformance.BackendMSSQL, db})
		})
	}
}

func columnZoneScenarios(t *testing.T, b liveDB) {
	ctx, db := context.Background(), b.db
	tables := []string{"zoned_events", "zoned_venues", "zoned_legacy"}
	dropTables(t, db, tables...)
	t.Cleanup(func() { dropTables(t, db, tables...) })
	for range 2 {
		if err := orm.AutoMigrateAll(ctx, db, []any{ZonedVenue{}, ZonedEvent{}}); err != nil {
			t.Fatal(err)
		}
	}
	if ch, err := orm.Diff[ZonedEvent](ctx, db); err != nil || !ch.Empty() {
		t.Errorf("Diff after migrating = %+v, %v; want no changes", ch, err)
	}
	events := orm.NewRepo[ZonedEvent](db)
	starts, logged := query.Col[time.Time]("starts"), query.Col[time.Time]("logged")
	name := query.Col[string]("name")
	// wall returns the text of a column of the event called n.
	wall := func(t *testing.T, col, n string) string {
		t.Helper()
		got, err := query.Raw[string](ctx, db, "SELECT "+wallText(b.id, col)+" FROM zoned_events WHERE name = '"+n+"'")
		if err != nil || len(got) != 1 {
			t.Fatalf("%s of %s = %v, %v", col, n, got, err)
		}
		return got[0]
	}
	if err := orm.NewRepo[ZonedVenue](db).Create(ctx, &ZonedVenue{Name: "hall"}); err != nil {
		t.Fatal(err)
	}

	t.Run("writes", func(t *testing.T) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		create, upsert, update, set, save := newZonedEvent("create"), newZonedEvent("upsert"), newZonedEvent("update"), newZonedEvent("set"), newZonedEvent("save")
		must(events.Create(ctx, &create))
		b1, b2 := newZonedEvent("batch1"), newZonedEvent("batch2")
		must(events.CreateInBatches(ctx, []*ZonedEvent{&b1, &b2}, 10))
		must(query.NewRepo[ZonedEvent](db).InsertMany(ctx, []ZonedEvent{newZonedEvent("many1"), newZonedEvent("many2")}))
		for _, e := range []*ZonedEvent{&upsert, &update, &set, &save} { // written with other times first
			now := *e
			later := zonedAt.Add(1000 * time.Hour)
			now.Starts, now.Ends, now.Reminded = later, nil, sql.NullTime{}
			must(events.Create(ctx, &now))
			e.ID = now.ID
		}
		must(query.NewRepo[ZonedEvent](db).Upsert(ctx, &upsert, query.OnConflict("name").DoUpdate("starts", "ends", "reminded")))
		must(events.Updates(ctx, &update, "starts", "ends", "reminded"))
		must(events.Save(ctx, &save))
		if _, err := query.Update[ZonedEvent](db).Set(starts.To(zonedAt), query.Col[*time.Time]("ends").To(&zonedAt),
			query.Col[sql.NullTime]("reminded").To(sql.NullTime{Time: zonedAt, Valid: true})).Filter(name.Eq("set")).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"create", "batch1", "batch2", "many1", "many2", "upsert", "update", "set", "save"} {
			if s, e, r := wall(t, "starts", n), wall(t, "ends", n), wall(t, "reminded", n); s != zonedStarts || e != zonedEnds || r != zonedReminded {
				t.Errorf("%s stored %s, %s, %s; want %s, %s, %s", n, s, e, r, zonedStarts, zonedEnds, zonedReminded)
			}
		}
	})

	t.Run("reads", func(t *testing.T) {
		all, err := events.Find(ctx)
		if err != nil || len(all) != 9 {
			t.Fatalf("Find = %d events, %v; want 9", len(all), err)
		}
		for _, e := range all {
			checkZoned(t, "Find "+e.Name, e)
		}
		for e, err := range query.Select[ZonedEvent](db).Iter(ctx) {
			if err != nil {
				t.Fatal(err)
			}
			checkZoned(t, "Iter "+e.Name, e)
		}
		raw, err := query.Raw[ZonedEvent](ctx, db, "SELECT * FROM zoned_events WHERE name = 'create'")
		if err != nil || len(raw) != 1 {
			t.Fatalf("Raw = %v, %v", raw, err)
		}
		checkZoned(t, "Raw", raw[0])
		venues, err := orm.NewRepo[ZonedVenue](db).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[ZonedVenue, ZonedEvent](ctx, db, venues, "Events"); err != nil || len(venues[0].Events) != 9 {
			t.Fatalf("Load = %d events, %v", len(venues[0].Events), err)
		}
		checkZoned(t, "Load", venues[0].Events[0])

		one := query.Select[ZonedEvent](db).Filter(name.Eq("create"))
		for how, col := range map[string]query.Column[time.Time]{"own": starts, "qualified": starts.Of("zoned_events"), "plain": logged} {
			got, err := query.Pluck(ctx, one, col)
			if err != nil || len(got) != 1 || !got[0].Equal(zonedAt) {
				t.Errorf("Pluck of the %s column = %v, %v; want %v", how, got, err, zonedAt)
			}
		}
		if got, err := query.Pluck(ctx, one, query.Col[*time.Time]("ends")); err != nil || len(got) != 1 || got[0] == nil || !got[0].Equal(zonedAt) {
			t.Errorf("Pluck of a pointer = %v, %v; want %v", got, err, zonedAt)
		}
		if b.id != conformance.BackendSQLite { // its MIN and MAX of a time are text
			for how, f := range map[string]func(context.Context, *query.SelectBuilder[ZonedEvent], query.Column[time.Time]) (time.Time, error){
				"Min": query.Min[ZonedEvent, time.Time], "Max": query.Max[ZonedEvent, time.Time]} {
				if got, err := f(ctx, one, starts); err != nil || !got.Equal(zonedAt) {
					t.Errorf("%s = %v, %v; want %v", how, got, err, zonedAt)
				}
			}
		}
		// A result type of its own says the zone itself.
		type span struct {
			Starts time.Time `orm:"starts,tz:America/Chicago"`
		}
		if got, err := query.Into[ZonedEvent, span](ctx, one, starts.Expr()); err != nil || len(got) != 1 || !got[0].Starts.Equal(zonedAt) {
			t.Errorf("Into = %v, %v; want %v", got, err, zonedAt)
		}
	})

	t.Run("filters", func(t *testing.T) {
		tokyo := zonedAt.In(time.FixedZone("", 9*3600)) // the same instant by another clock
		for how, p := range map[string]query.Predicate{
			"Eq":      starts.Eq(tokyo),
			"In":      starts.In(zonedAt.Add(time.Hour), tokyo),
			"Le":      starts.Le(tokyo),
			"Ge":      starts.Ge(tokyo),
			"pointer": query.Col[*time.Time]("ends").Eq(&tokyo),
			"null":    query.Col[sql.NullTime]("reminded").Eq(sql.NullTime{Time: tokyo, Valid: true}),
			"plain":   logged.Eq(tokyo),
		} {
			if n, err := query.Select[ZonedEvent](db).Filter(p).Count(ctx); err != nil || n != 9 {
				t.Errorf("%s matches %d events, %v; want 9", how, n, err)
			}
		}
		for how, p := range map[string]query.Predicate{"Lt": starts.Lt(tokyo), "Gt": starts.Gt(tokyo), "Ne": starts.Ne(tokyo)} {
			if n, err := query.Select[ZonedEvent](db).Filter(p).Count(ctx); err != nil || n != 0 {
				t.Errorf("%s matches %d events, %v; want none", how, n, err)
			}
		}
	})

	t.Run("returning", func(t *testing.T) {
		upd := query.Update[ZonedEvent](db).Set(starts.To(zonedAt)).Filter(name.Eq("set"))
		if db.Dialect().Features().Has(dialect.FeatReturning) {
			got, err := upd.Returning(ctx)
			if err != nil || len(got) != 1 {
				t.Fatalf("Returning = %v, %v", got, err)
			}
			checkZoned(t, "Returning", got[0])
		}
		if db.Dialect().Features().Has(dialect.FeatReturningOld) {
			got, err := upd.ReturningChanges(ctx)
			if err != nil || len(got) != 1 {
				t.Fatalf("ReturningChanges = %v, %v", got, err)
			}
			checkZoned(t, "Before", got[0].Before)
			checkZoned(t, "After", got[0].After)
		}
	})

	t.Run("soft delete", func(t *testing.T) {
		e := newZonedEvent("gone")
		if err := events.Create(ctx, &e); err != nil {
			t.Fatal(err)
		}
		if err := events.Delete(ctx, &e); err != nil {
			t.Fatal(err)
		}
		got, err := events.OnlyDeleted().Get(ctx, e.ID)
		if err != nil || !got.DeletedAt.Valid {
			t.Fatalf("Get = %+v, %v", got, err)
		}
		if ago := time.Since(got.DeletedAt.Time); ago < -time.Minute || ago > time.Minute {
			t.Errorf("deleted %v ago", ago)
		}
		if s := wall(t, "deleted_at", "gone"); s != got.DeletedAt.Time.Format(time.DateTime) && !strings.HasPrefix(s, got.DeletedAt.Time.Format("2006-01-02 15:04")) {
			t.Errorf("stored %s for %v", s, got.DeletedAt.Time)
		}
	})

	t.Run("null and zero", func(t *testing.T) {
		zero := ZonedEvent{VenueID: 2, Name: "zero", Reminded: sql.NullTime{Valid: true}, Ends: new(time.Time)}
		null := ZonedEvent{VenueID: 2, Name: "null"}
		for _, e := range []*ZonedEvent{&zero, &null} {
			if err := events.Create(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
		got, err := events.Get(ctx, zero.ID)
		if err != nil || !got.Starts.IsZero() || got.Ends == nil || !got.Ends.IsZero() || !got.Reminded.Valid || !got.Reminded.Time.IsZero() {
			t.Errorf("the zero time reads back as %+v, %v", got, err)
		}
		if got, err = events.Get(ctx, null.ID); err != nil || got.Ends != nil || got.Reminded.Valid {
			t.Errorf("NULL reads back as %+v, %v", got, err)
		}
		if n, err := query.Select[ZonedEvent](db).Filter(starts.Eq(time.Time{})).Count(ctx); err != nil || n != 2 {
			t.Errorf("a filter on the zero time matches %d events, %v; want 2", n, err)
		}
	})

	t.Run("repeated hour", func(t *testing.T) {
		// Both are 01:30 on the clocks of Chicago, which cannot tell them apart.
		for i, at := range []time.Time{time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC), time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)} {
			e := newZonedEvent(fmt.Sprint("autumn", i))
			e.Starts = at
			if err := events.Create(ctx, &e); err != nil {
				t.Fatal(err)
			}
			got, err := events.Get(ctx, e.ID)
			if err != nil {
				t.Fatal(err)
			}
			if s := got.Starts.Format(time.DateTime); s != "2026-11-01 01:30:00" || wall(t, "starts", e.Name) != s {
				t.Errorf("%v reads back as %s", at, s)
			}
		}
	})

	t.Run("table of another application", func(t *testing.T) {
		typ := "datetime"
		if b.id == conformance.BackendPostgres {
			typ = "timestamp"
		}
		execAll(t, db, "CREATE TABLE zoned_legacy (id INTEGER NOT NULL PRIMARY KEY, starts "+typ+" NOT NULL, ends "+typ+" NULL)")
		lit := func(s string) string {
			if b.id == conformance.BackendMSSQL { // DATETIME reads a space-separated literal by the session's date order
				s = strings.Replace(s, " ", "T", 1)
			}
			return "'" + s + "'"
		}
		execAll(t, db, "INSERT INTO zoned_legacy (id, starts, ends) VALUES (1, "+lit(zonedStarts)+", "+lit(zonedEnds)+")")
		legacy := query.NewRepo[ZonedLegacy](db)
		if err := legacy.InsertMany(ctx, []ZonedLegacy{{ID: 2, Starts: zonedAt, Ends: &zonedAt}}); err != nil {
			t.Fatal(err)
		}
		got, err := legacy.Find(ctx, starts.Eq(zonedAt), query.Col[*time.Time]("ends").Eq(&zonedAt))
		if err != nil || len(got) != 2 {
			t.Fatalf("Find = %v, %v; want both rows", got, err)
		}
		for _, l := range got {
			if !l.Starts.Equal(zonedAt) || l.Ends == nil || !l.Ends.Equal(zonedAt) {
				t.Errorf("row %d reads %v, %v; want %v", l.ID, l.Starts, l.Ends, zonedAt)
			}
		}
		text, err := query.Raw[string](ctx, db, "SELECT "+wallText(b.id, "starts")+" FROM zoned_legacy ORDER BY id")
		if err != nil || len(text) != 2 || text[0] != zonedStarts || text[1] != zonedStarts {
			t.Errorf("stored %v, %v; want %s twice", text, err, zonedStarts)
		}
	})

	t.Run("column with a zone", func(t *testing.T) {
		typ := map[conformance.BackendID]string{conformance.BackendPostgres: "timestamptz", conformance.BackendMSSQL: "datetimeoffset"}[b.id]
		if typ == "" {
			t.Skip("the backend has no column type with a zone")
		}
		dropTables(t, db, "zoned_legacy")
		execAll(t, db, "CREATE TABLE zoned_legacy (id INTEGER NOT NULL PRIMARY KEY, starts "+typ+" NOT NULL, ends "+typ+" NULL)",
			"INSERT INTO zoned_legacy (id, starts) VALUES (1, '2026-07-02 03:30:00 +00:00')")
		_, err := query.NewRepo[ZonedLegacy](db).Find(ctx)
		if err == nil || !strings.Contains(err.Error(), `"starts"`) || !strings.Contains(strings.ToLower(err.Error()), typ) {
			t.Errorf("reading a %s column: %v, want an error naming it", typ, err)
		}
	})
}
