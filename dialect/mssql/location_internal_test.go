package mssql

import (
	"bytes"
	"database/sql"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

func newYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	return loc
}

// TestComparedParams: a parameter is compared, or assigned to a column, by the
// clause it is in, whatever is quoted, commented or nested around it.
func TestComparedParams(t *testing.T) {
	for query, want := range map[string][]string{
		"SELECT * FROM t WHERE at >= @p1 AND at < @P2":                                       {"p1", "p2"},
		"SELECT DATEDIFF(day, at, @p1) FROM t":                                               {"p1"},
		"SELECT * FROM t JOIN u ON u.at = @p1 GROUP BY a HAVING MAX(at) > @p2":               {"p1", "p2"},
		"INSERT INTO t (at, b) VALUES (@p1, @p2)":                                            {},
		"INSERT INTO t (at) SELECT @p1 FROM u WHERE u.at < @p2":                              {"p2"},
		"UPDATE t SET at = @p1 OUTPUT INSERTED.at WHERE at = @p2":                            {"p2"},
		"UPDATE t SET at = (SELECT MAX(at) FROM u WHERE at < @p1), b = @p2 WHERE id = @p3":   {"p1", "p3"},
		"UPDATE t SET at = CASE WHEN at < @p1 THEN @p2 ELSE @p3 END, c = @p4 WHERE id = @p5": {"p1", "p5"},
		"SELECT * FROM t WHERE at = CASE WHEN a = 1 THEN @p1 ELSE @p2 END AND b = @p3":       {"p1", "p2", "p3"},
		"DELETE FROM t WHERE at IN (@p1, @p2)":                                               {"p1", "p2"},
		"MERGE INTO t WITH (HOLDLOCK) AS d USING (VALUES (@p1, @p2)) AS s (id, at) ON d.id = s.id AND d.x = @p3 WHEN MATCHED THEN UPDATE SET at = @p4 WHEN NOT MATCHED THEN INSERT (at) VALUES (@p5);": {"p3"},
		"INSERT INTO t (at) VALUES (@p1); SELECT * FROM t WHERE at = @p2": {"p2"},
		"EXEC p @since = @p1": {},
		"UPDATE t SET at = @p1, a = ' WHERE ''', [where]]] = 2, b = @p2 -- WHERE\n, c = @p3": {},
		"UPDATE t SET /* WHERE /* */ ON */ at = @p1 WHERE at < @p1":                          {"p1"},
		"IF @since > @p1 SELECT 1": {"p1", "since"},
		"'unterminated @p1":        {},
		"":                         {},
	} {
		got := slices.Sorted(maps.Keys(comparedParams(query)))
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %v, want %v", query, got, want)
		}
	}
}

// bindIn is what the driver is given for args in a database whose zone-less
// columns are in loc.
func bindIn(loc *time.Location, query string, args ...any) []any {
	z := &zone{loc: loc}
	return z.wallClocks(query, z.args(args))
}

// TestZoneArgs: a time that a statement stores keeps its instant and gets the
// zone's offset, one that it compares is the zone's wall clock with none, in each
// form an argument carries a time. Without a zone every time is UTC.
func TestZoneArgs(t *testing.T) {
	ny := newYork(t)
	at := time.Date(2026, 12, 22, 15, 0, 0, 123, time.UTC)
	wall := wallClock(time.Date(2026, 12, 22, 10, 0, 0, 123, time.UTC))
	in := []any{at, &at, sql.Named("At", at), "text", nil, mssqldriver.DateTimeOffset(at)}
	orig := slices.Clone(in)

	stored := bindIn(ny, "EXEC p @p1, @p2, @at, @p4, @p5, @p6", in...)
	for i := range 3 {
		v := stored[i]
		if n, ok := v.(sql.NamedArg); ok {
			v = n.Value
		}
		if got, ok := v.(time.Time); !ok || !got.Equal(at) || got.Format("15:04 -07:00") != "10:00 -05:00" {
			t.Errorf("stored argument %d = %#v, want 10:00 -05:00", i, v)
		}
	}
	compared := bindIn(ny, "SELECT 1 WHERE 1 IN (@p1, @p2, @at, @p4, @p5, @p6)", in...)
	if want := []any{wall, wall, sql.Named("At", wall), "text", nil, mssqldriver.DateTimeOffset(at)}; !reflect.DeepEqual(compared, want) {
		t.Errorf("compared arguments = %v, want %v", compared, want)
	}
	if !reflect.DeepEqual(in, orig) {
		t.Error("the arguments passed in were modified")
	}

	local := at.In(ny)
	if got := bindIn(nil, "SELECT 1 WHERE at = @p1", local)[0]; got != at {
		t.Errorf("without a zone = %#v, want %v in UTC", got, at)
	}
	d1 := bindIn(ny, "SELECT 1 WHERE at = @p1", mssqldriver.DateTime1(at))[0].(mssqldriver.DateTime1)
	if got := time.Time(d1).Format("15:04"); got != "10:00" {
		t.Errorf("DateTime1 shows %s, want the zone's wall clock 10:00", got)
	}
}

// TestZoneRoundTrip: the wall clock an argument stores reads back as the same
// instant, for the zero time, and for a time from before the zone had an offset of
// whole minutes, the most a datetimeoffset can hold.
func TestZoneRoundTrip(t *testing.T) {
	for _, loc := range []*time.Location{newYork(t), time.FixedZone("east", 9*3600+30*60), time.UTC} {
		z := &zone{loc: loc}
		for _, at := range []time.Time{
			{},
			time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
			time.Date(1, 1, 1, 10, 30, 0, 0, loc), // a time column
			time.Date(1850, 3, 4, 5, 6, 7, 0, loc),
		} {
			arg := z.args([]any{at})[0].(time.Time)
			if _, offset := arg.Zone(); offset%60 != 0 {
				t.Errorf("%v in %v is bound with an offset of %ds", at, loc, offset)
			}
			for _, typ := range []string{"DATETIME", "DATETIME2", "SMALLDATETIME", "DATE", "TIME"} {
				// The driver returns the column's wall clock labelled UTC.
				if got := z.readTime(typ)(withWallClock(arg, time.UTC)); !got.Equal(at) {
					t.Errorf("%v through a %s in %v reads back as %v", at, typ, loc, got)
				}
			}
		}
		if z.readTime("DATETIMEOFFSET") != nil {
			t.Error("a datetimeoffset column is converted")
		}
	}
	if (&zone{}).readTime("DATETIME2") != nil {
		t.Error("without a zone a datetime2 column is converted")
	}
}

// TestWithLocationOtherHandle: the option can't apply to a handle of another
// backend, and says so.
func TestWithLocationOtherHandle(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	db := sqladapter.Open(sql.OpenDB(otherConnector{}), sqlgen.MSSQL, nil, liteorm.WithLogger(log), WithLocation(time.UTC))
	defer func() { _ = db.Close() }()
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "WithLocation") {
		t.Errorf("log = %q, want a warning naming WithLocation", buf.String())
	}
}
