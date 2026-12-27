package sqlgen

import (
	"testing"
	"time"

	"liteorm.org/dialect"
)

type timeHolder interface {
	HeldTime(sqlType string, t time.Time) time.Time
}

// TestHeldTime cuts a time to the precision of each type.
func TestHeldTime(t *testing.T) {
	at := time.Date(2031, 2, 3, 4, 5, 59, 987_654_321, time.UTC)
	const same = "04:05:59.987654321"
	for _, c := range []struct {
		d    dialect.Dialect
		want map[string]string
	}{
		{Postgres, map[string]string{
			"timestamptz": "04:05:59.987654", "TIMESTAMP": "04:05:59.987654", "timestamp(3)": "04:05:59.987", "timestamptz (0)": "04:05:59", "timestamp(1) with time zone": "04:05:59.9",
			"timestamp with time zone": "04:05:59.987654", "timestamp(9)": "04:05:59.987654", "date": same, "time": same, "timestamp(x)": same, "bigint": same, "text": same, "": same,
		}},
		{MySQL, map[string]string{
			"datetime": "04:05:59", "TIMESTAMP": "04:05:59", "datetime(3)": "04:05:59.987", "DATETIME( 6 )": "04:05:59.987654", "timestamp(2) null": "04:05:59.98", "timestamp not null": "04:05:59",
			"datetime(0)": "04:05:59", "date": same, "time(3)": same, "varchar(30)": same,
		}},
		{MSSQL, map[string]string{
			"datetime": "04:05:59.987", "smalldatetime": "04:05:00", "datetime2": "04:05:59.9876543", "DATETIME2(3)": "04:05:59.987", "datetimeoffset(0)": "04:05:59", "datetimeoffset": "04:05:59.9876543",
			"date": same, "time": same, "nvarchar(50)": same, "timestamp": same,
		}},
	} {
		for sqlType, want := range c.want {
			if got := c.d.(timeHolder).HeldTime(sqlType, at).Format("15:04:05.999999999"); got != want {
				t.Errorf("%s: a %q holds %s, want %s", c.d.Name(), sqlType, got, want)
			}
		}
	}
	if _, ok := SQLite.(timeHolder); ok {
		t.Error("SQLite keeps every digit whatever a column is declared")
	}
}

// TestHeldTimeDateTime: a time read from a DATETIME is one that it holds, and none is much
// later than the time given.
func TestHeldTimeDateTime(t *testing.T) {
	hold := func(at time.Time) time.Time { return MSSQL.(timeHolder).HeldTime("datetime", at) }
	start := time.Date(2031, 2, 3, 4, 5, 59, 0, time.UTC)
	for ms := range 1000 {
		at := start.Add(time.Duration(ms)*time.Millisecond + 999_999)
		got := hold(at)
		if late := got.Sub(at); late > time.Millisecond || late < -4*time.Millisecond {
			t.Fatalf("%s became %s", at, got)
		}
		if d := got.Nanosecond() / 1e6 % 10; got.Nanosecond()%1e6 != 0 || d != 0 && d != 3 && d != 7 {
			t.Fatalf("%s became %s, which no DATETIME reads as", at, got)
		}
	}
}
