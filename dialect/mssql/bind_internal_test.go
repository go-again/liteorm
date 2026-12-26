package mssql

import (
	"database/sql"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/golang-sql/civil"
	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/internal/typedarg"
)

// TestBindDeclared: a marked argument takes the driver type of its column when
// that type carries it unchanged, and binds as if unmarked otherwise.
func TestBindDeclared(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 123_456_789, time.UTC)
	early := time.Date(1752, 12, 31, 0, 0, 0, 0, time.UTC)
	wall := func(k typedarg.Kind, t time.Time) any {
		return typedarg.MarkWallClock(k, time.FixedZone("", 3600), t)
	}
	for name, c := range map[string]struct{ in, want any }{
		"datetime":           {typedarg.Arg{Kind: typedarg.DateTime, V: at}, mssqldriver.DateTime1(at)},
		"before DATETIME":    {typedarg.Arg{Kind: typedarg.DateTime, V: early}, early},
		"zero time":          {typedarg.Arg{Kind: typedarg.DateTime, V: time.Time{}}, time.Time{}},
		"date":               {typedarg.Arg{Kind: typedarg.Date, V: at}, civil.Date{Year: 2026, Month: 12, Day: 22}},
		"time":               {typedarg.Arg{Kind: typedarg.TimeOfDay, V: at}, civil.Time{Hour: 10, Nanosecond: 123_456_789}},
		"datetimeoffset":     {typedarg.Arg{Kind: typedarg.Instant, V: at}, at},
		"varchar":            {typedarg.Arg{Kind: typedarg.VarChar, V: "abc"}, mssqldriver.VarChar("abc")},
		"empty varchar":      {typedarg.Arg{Kind: typedarg.VarChar, V: ""}, mssqldriver.VarChar("")},
		"beyond ASCII":       {typedarg.Arg{Kind: typedarg.VarChar, V: "é"}, "é"},
		"invalid UTF-8":      {typedarg.Arg{Kind: typedarg.VarChar, V: "a\xff"}, "a\xff"},
		"named":              {sql.Named("p", typedarg.Arg{Kind: typedarg.VarChar, V: "abc"}), sql.Named("p", mssqldriver.VarChar("abc"))},
		"a driver type":      {typedarg.Arg{Role: typedarg.Compared, V: mssqldriver.VarChar("é")}, mssqldriver.VarChar("é")},
		"a NULL":             {typedarg.Arg{Role: typedarg.Written, V: sql.NullTime{}}, sql.NullTime{}},
		"wall clock":         {wall(typedarg.None, at), civil.DateTimeOf(at.Add(time.Hour))},
		"wall, datetime":     {wall(typedarg.DateTime, at), mssqldriver.DateTime1(at.Add(time.Hour))},
		"wall, early":        {wall(typedarg.DateTime, early), civil.DateTimeOf(early.Add(time.Hour))},
		"wall, date":         {wall(typedarg.Date, at), civil.Date{Year: 2026, Month: 12, Day: 22}},
		"wall, time":         {wall(typedarg.TimeOfDay, at), civil.Time{Hour: 11, Nanosecond: 123_456_789}},
		"wall, zero time":    {wall(typedarg.None, time.Time{}), civil.DateTimeOf(time.Time{})},
		"an unmarked time":   {at, at},
		"an unmarked string": {"abc", "abc"},
		"an int8":            {int8(-1), int32(-1)},
		"a NULL id":          {mssqldriver.NullUniqueIdentifier{}, nil},
		"an id":              {mssqldriver.NullUniqueIdentifier{UUID: mssqldriver.UniqueIdentifier{1}, Valid: true}, mssqldriver.NullUniqueIdentifier{UUID: mssqldriver.UniqueIdentifier{1}, Valid: true}},
		"a marked int8":      {typedarg.Arg{Role: typedarg.Written, V: int8(-128)}, int32(-128)},
		"a named int8":       {sql.Named("n", int8(-1)), sql.Named("n", int32(-1))},
	} {
		in := []any{int64(1), c.in}
		got := (&zone{}).bind("", in)
		if got[1] != c.want || got[0] != int64(1) {
			t.Errorf("%s: bound %#v, want %#v", name, got[1], c.want)
		}
		if in[1] != c.in {
			t.Errorf("%s: bind modified its input", name)
		}
	}
	plain := []any{int64(1), "x"}
	if out := (&zone{}).bind("", plain); &out[0] != &plain[0] {
		t.Error("bind copied args it did not change")
	}
}

// TestBindInZone: with a zone set, a time that a statement stores keeps its instant
// and gets the zone's offset, and one that it compares is the zone's wall clock with
// none, in each form an argument carries a time. A mark tells which it is, whatever
// the statement reads like; without one the clause the parameter is in does.
func TestBindInZone(t *testing.T) {
	ny := newYork(t)
	at := time.Date(2026, 12, 22, 15, 0, 0, 123, time.UTC)
	wall := civil.DateTimeOf(time.Date(2026, 12, 22, 10, 0, 0, 123, time.UTC))
	z := &zone{loc: ny}
	const (
		stores   = "EXEC p @p1, @p2, @at, @p4, @p5, @p6"
		compares = "SELECT 1 WHERE 1 IN (@p1, @p2, @at, @p4, @p5, @p6)"
	)
	args := func(r typedarg.Role) []any {
		as := []any{at, &at, sql.Named("At", at), "text", nil, mssqldriver.DateTimeOffset(at)}
		if r != typedarg.Unknown {
			typedarg.Place(as, r)
		}
		return as
	}
	for name, c := range map[string]struct {
		query  string
		role   typedarg.Role
		stored bool
	}{
		"unmarked, stored":            {stores, typedarg.Unknown, true},
		"unmarked, compared":          {compares, typedarg.Unknown, false},
		"written in a comparison":     {compares, typedarg.Written, true},
		"compared outside any clause": {stores, typedarg.Compared, false},
	} {
		in := args(c.role)
		orig := slices.Clone(in)
		got := z.bind(c.query, in)
		if !reflect.DeepEqual(in, orig) {
			t.Errorf("%s: the arguments passed in were modified", name)
		}
		for i := range 3 {
			v := got[i]
			if n, ok := v.(sql.NamedArg); ok {
				v = n.Value
			}
			if !c.stored {
				if v != any(wall) {
					t.Errorf("%s: argument %d = %#v, want %v", name, i, v, wall)
				}
			} else if tm, ok := v.(time.Time); !ok || !tm.Equal(at) || tm.Format("15:04 -07:00") != "10:00 -05:00" {
				t.Errorf("%s: argument %d = %#v, want 10:00 -05:00", name, i, v)
			}
		}
		if want := []any{"text", nil, mssqldriver.DateTimeOffset(at)}; !reflect.DeepEqual(got[3:], want) {
			t.Errorf("%s: the other arguments = %#v, want %#v", name, got[3:], want)
		}
	}

	// The declared type of the column goes before the role.
	for _, r := range []typedarg.Role{typedarg.Compared, typedarg.Written} {
		in := []any{
			typedarg.Arg{Kind: typedarg.Instant, Role: r, V: at},
			typedarg.Arg{Kind: typedarg.DateTime, Role: r, V: at},
			typedarg.Arg{Kind: typedarg.Date, Role: r, V: time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)}, // the 22nd in New York
			typedarg.Arg{Kind: typedarg.TimeOfDay, Role: r, V: at},
		}
		got := z.bind("", in)
		if tm, ok := got[0].(time.Time); !ok || !tm.Equal(at) {
			t.Errorf("%v datetimeoffset = %#v, want the instant", r, got[0])
		}
		if d, ok := got[1].(mssqldriver.DateTime1); !ok || time.Time(d).Format("15:04") != "10:00" {
			t.Errorf("%v datetime = %#v, want the wall clock 10:00", r, got[1])
		}
		if want := []any{civil.Date{Year: 2026, Month: 12, Day: 22}, civil.Time{Hour: 10, Nanosecond: 123}}; !reflect.DeepEqual(got[2:], want) {
			t.Errorf("%v date and time = %#v, want %#v", r, got[2:], want)
		}
	}

	local := at.In(ny)
	for _, a := range []any{local, typedarg.Arg{Role: typedarg.Compared, V: local}} {
		if got := (&zone{}).bind("SELECT 1 WHERE at = @p1", []any{a})[0]; got != at {
			t.Errorf("without a zone = %#v, want %v in UTC", got, at)
		}
	}
	d1 := z.bind(stores, []any{mssqldriver.DateTime1(at)})[0].(mssqldriver.DateTime1)
	if got := time.Time(d1).Format("15:04"); got != "10:00" {
		t.Errorf("DateTime1 shows %s, want the zone's wall clock 10:00", got)
	}
}

// TestBindWallClockIgnoresZone: a time marked as a wall clock goes as the date and
// time of day it shows, stored or compared, whatever zone WithLocation sets.
func TestBindWallClockIgnoresZone(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip(err)
	}
	at := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	want := civil.DateTimeOf(at.In(chicago))
	z := &zone{loc: newYork(t)}
	for _, r := range []typedarg.Role{typedarg.Written, typedarg.Compared, typedarg.Unknown} {
		args := []any{typedarg.MarkWallClock(typedarg.None, chicago, at)}
		if r != typedarg.Unknown {
			typedarg.Place(args, r)
		}
		if got := z.bind("SELECT 1 WHERE x = @p1", args); got[0] != want {
			t.Errorf("role %v: bound %#v, want %#v", r, got[0], want)
		}
	}
}
