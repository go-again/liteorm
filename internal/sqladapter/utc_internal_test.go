package sqladapter

import (
	"database/sql"
	"testing"
	"time"
)

func TestUTCTimesBindsEveryTimeInUTC(t *testing.T) {
	plus2 := time.FixedZone("plus2", 2*60*60)
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, plus2)
	var nilTime *time.Time
	var nilNull *sql.NullTime
	args := []any{
		at,
		&at,
		sql.Named("p", at),
		sql.NullTime{Time: at, Valid: true},
		sql.Null[time.Time]{V: at, Valid: true},
		sql.NullTime{},
		nilTime,
		nilNull,
		"text",
		int64(7),
	}
	orig := append([]any(nil), args...)
	got, err := runner{args: UTCTimes}.bind("", args)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range args {
		if a != orig[i] {
			t.Fatalf("bind modified its input at %d", i)
		}
	}
	for i := range 5 {
		v := got[i]
		if n, ok := v.(sql.NamedArg); ok {
			v = n.Value
		}
		tm, ok := v.(time.Time)
		if !ok || tm.Location() != time.UTC || !tm.Equal(at) {
			t.Errorf("arg %d (%T) bound as %#v, want %v in UTC", i, args[i], v, at)
		}
	}
	for i := 5; i < len(args); i++ {
		if got[i] != args[i] {
			t.Errorf("arg %d (%T) = %#v, want it unchanged", i, args[i], got[i])
		}
	}

	utc := []any{at.UTC(), "x"}
	if out := UTCTimes(utc); &out[0] != &utc[0] {
		t.Error("UTCTimes copied args that bind no non-UTC time")
	}
}
