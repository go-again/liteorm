package sqladapter

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"liteorm.org/internal/typedarg"
)

func TestUTCTimesBindsEveryTimeInUTC(t *testing.T) {
	plus2 := time.FixedZone("plus2", 2*60*60)
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, plus2)
	var nilTime *time.Time
	var nilNull *sql.NullTime
	ptr, inAny := &at, any(at)
	args := []any{
		at,
		&at,
		sql.Named("p", at),
		sql.NullTime{Time: at, Valid: true},
		sql.Null[time.Time]{V: at, Valid: true},
		&ptr,
		&inAny,
		sql.NullTime{},
		nilTime,
		nilNull,
		"text",
		int64(7),
	}
	orig := append([]any(nil), args...)
	got, err := runner{args: UTCTimes}.bind(context.Background(), "", args)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range args {
		if a != orig[i] {
			t.Fatalf("bind modified its input at %d", i)
		}
	}
	for i := range 7 {
		v := got[i]
		if n, ok := v.(sql.NamedArg); ok {
			v = n.Value
		}
		tm, ok := v.(time.Time)
		if !ok || tm.Location() != time.UTC || !tm.Equal(at) {
			t.Errorf("arg %d (%T) bound as %#v, want %v in UTC", i, args[i], v, at)
		}
	}
	for i := 7; i < len(args); i++ {
		if got[i] != args[i] {
			t.Errorf("arg %d (%T) = %#v, want it unchanged", i, args[i], got[i])
		}
	}

	marked := []any{typedarg.Arg{Kind: typedarg.DateTime, V: at}, typedarg.Arg{Kind: typedarg.VarChar, V: "x"}}
	out := UTCTimes(marked)
	if m, ok := out[0].(typedarg.Arg); !ok || m.Kind != typedarg.DateTime || m.V != any(at.UTC()) {
		t.Errorf("a marked time bound as %#v, want it marked and in UTC", out[0])
	}
	if out[1] != marked[1] || marked[0].(typedarg.Arg).V != any(at) {
		t.Errorf("UTCTimes = %#v from %#v, want the string unchanged and its input too", out, marked)
	}
	out = RewriteTimes(marked, func(time.Time) (any, bool) { return "text", true })
	if out[0] != "text" {
		t.Errorf("a marked time rewritten to a string = %#v, want the string", out[0])
	}

	utc := []any{at.UTC(), "x"}
	if out := UTCTimes(utc); &out[0] != &utc[0] {
		t.Error("UTCTimes copied args that bind no non-UTC time")
	}
}
