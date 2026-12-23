package sqladapter

import (
	"database/sql"
	"reflect"
	"testing"
	"time"
)

type namedTime time.Time

// TestTimeDest: a converted time reaches every kind of destination database/sql
// stores a time or a NULL in, and the others are errors.
func TestTimeDest(t *testing.T) {
	plus1 := func(t time.Time) time.Time { return t.Add(time.Hour) }
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	want := at.Add(time.Hour)
	text := want.Format(time.RFC3339Nano)
	var nilTime *time.Time
	for _, c := range []struct {
		dest             any
		want, wantOnNull any // the value dest points to; nil: an error
	}{
		{new(time.Time), want, nil},
		{new(*time.Time), &want, nilTime},
		{new(any), want, "nil"},
		{new(sql.NullTime), sql.NullTime{Time: want, Valid: true}, sql.NullTime{}},
		{new(sql.Null[time.Time]), sql.Null[time.Time]{V: want, Valid: true}, sql.Null[time.Time]{}},
		{new(namedTime), namedTime(want), nil},
		{new(string), text, nil},
		{new([]byte), []byte(text), []byte(nil)},
		{new(sql.RawBytes), sql.RawBytes(text), sql.RawBytes(nil)},
		{new(int64), nil, nil},
		{time.Time{}, nil, nil},
		{nilTime, nil, nil},
	} {
		for src, want := range map[any]any{at: c.want, nil: c.wantOnNull} {
			err := (&timeDest{dest: c.dest, convert: plus1}).Scan(src)
			if want == nil {
				if err == nil {
					t.Errorf("Scan(%v) into %T succeeded, want an error", src, c.dest)
				}
				continue
			}
			if want == "nil" {
				want = any(nil)
			}
			if got := reflect.ValueOf(c.dest).Elem().Interface(); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("Scan(%v) into %T = %#v, %v; want %#v", src, c.dest, got, err, want)
			}
		}
	}
}
