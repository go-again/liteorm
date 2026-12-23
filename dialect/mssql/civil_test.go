package mssql_test

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	mssqldb "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/query"
)

// civilRow has a field of one of the civil types, which go-mssqldb takes as
// parameters but does not scan.
type civilRow[D any] struct {
	ID int64
	At D `db:"at"`
}

func (civilRow[D]) TableName() string { return "civil_rows" }

// refusesCivil checks that a column read into a civil value of v's type is an
// error naming the column, and that the builder refuses the model.
func refusesCivil[D any](t *testing.T, sess liteorm.Session, column string, _ D) {
	t.Helper()
	rows, err := query.Raw[civilRow[D]](t.Context(), sess, "SELECT CAST(1 AS bigint) AS id, "+column+" AS at")
	if err == nil || !strings.Contains(err.Error(), `"at"`) || !strings.Contains(err.Error(), "civil.") {
		t.Errorf("Raw of %s = %+v, %v; want an error naming the column and its type", column, rows, err)
	}
	ptrs, err := query.Raw[civilRow[*D]](t.Context(), sess, "SELECT CAST(1 AS bigint) AS id, "+column+" AS at")
	if err == nil || !strings.Contains(err.Error(), `"at"`) {
		t.Errorf("Raw of %s through a pointer = %+v, %v; want an error naming the column", column, ptrs, err)
	}
	if _, err := query.Select[civilRow[D]](sess).All(t.Context()); err == nil || !strings.Contains(err.Error(), "field At:") || !strings.Contains(err.Error(), "civil.") {
		t.Errorf("Select over %s: %v; want an error naming the field and its type", column, err)
	}
}

// shiftRow maps the civil columns through the driver's Null types.
type shiftRow struct {
	ID    int64                `orm:"id,pk,noauto"`
	Day   mssqldb.NullDate     `orm:"day"`
	Start mssqldb.NullDateTime `orm:"start"`
	Clock mssqldb.NullTime     `orm:"clock"`
}

func (shiftRow) TableName() string { return "civil_shifts" }

// TestCivilFields: a field of a civil type is never left at zero in silence, and
// the driver's own Null types read the same columns.
func TestCivilFields(t *testing.T) {
	ctx := context.Background()
	db := openLive(t)

	const (
		date     = "CAST('2026-12-22' AS date)"
		dateTime = "CAST('2026-12-22T10:20:30' AS datetime)"
		clock    = "CAST('10:20:30' AS time)"
	)
	refusesCivil(t, db, date, mssqldb.NullDate{}.Date)
	refusesCivil(t, db, dateTime, mssqldb.NullDateTime{}.DateTime)
	refusesCivil(t, db, clock, mssqldb.NullTime{}.Time)

	type nulls struct {
		Day   mssqldb.NullDate     `db:"day"`
		At    mssqldb.NullDateTime `db:"at"`
		Clock mssqldb.NullTime     `db:"clock"`
		None  mssqldb.NullDateTime `db:"none"`
	}
	got, err := query.Raw[nulls](ctx, db, "SELECT "+date+" AS day, "+dateTime+" AS at, "+clock+" AS clock, CAST(NULL AS datetime) AS none")
	if err != nil || len(got) != 1 {
		t.Fatalf("Raw into the Null types = %+v, %v", got, err)
	}
	r := got[0]
	if r.Day.Date.String() != "2026-12-22" || r.At.DateTime.String() != "2026-12-22T10:20:30" || r.Clock.Time.String() != "10:20:30" || r.None.Valid {
		t.Errorf("Raw into the Null types = %+v", r)
	}
}

// TestCivilNullTypesRoundTrip: the driver's Null types write date, datetime2 and
// time columns, set and NULL, filter them and read them back.
func TestCivilNullTypesRoundTrip(t *testing.T) {
	db := openLive(t)
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("DROP TABLE IF EXISTS civil_shifts")
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE IF EXISTS civil_shifts") })
	exec("CREATE TABLE civil_shifts (id bigint PRIMARY KEY, day date, start datetime2, clock time)")

	set := shiftRow{ID: 1}
	at := time.Date(2026, 12, 22, 10, 20, 30, 0, time.UTC)
	for _, s := range []sql.Scanner{&set.Day, &set.Start, &set.Clock} {
		if err := s.Scan(at); err != nil {
			t.Fatal(err)
		}
	}
	rows := []shiftRow{set, {ID: 2}}
	repo := query.NewRepo[shiftRow](db)
	for i := range rows {
		if err := repo.Insert(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := query.Select[shiftRow](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
	if err != nil || !slices.Equal(got, rows) {
		t.Errorf("read back %+v, %v; want %+v", got, err, rows)
	}
	n, err := query.Select[shiftRow](db).Filter(query.Col[mssqldb.NullDateTime]("start").Eq(set.Start)).Count(ctx)
	if err != nil || n != 1 {
		t.Errorf("filter on start = %d, %v; want 1", n, err)
	}
}

// openLive opens LITEORM_MSSQL_DSN, skipping the test when it is unset.
func openLive(t *testing.T) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server scenario")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
