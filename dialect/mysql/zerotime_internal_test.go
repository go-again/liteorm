package mysql

import (
	"database/sql"
	"reflect"
	"testing"
	"time"
)

// TestBindZeroTime: only the zero instant is rewritten, in whatever form an
// argument carries it, to its wall clock in the driver's zone; every other
// argument reaches the driver as it is.
func TestBindZeroTime(t *testing.T) {
	const text = "0001-01-01 00:00:00"
	set := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	var nilTime *time.Time
	in := []any{
		time.Time{}, &time.Time{}, sql.Named("p", time.Time{}), time.Time{}.In(time.FixedZone("", 3600)),
		set, &set, sql.NullTime{}, nilTime, nil, 0, "",
	}
	want := []any{text, text, sql.Named("p", text), text, set, &set, sql.NullTime{}, nilTime, nil, 0, ""}
	if got := bindZeroTime(time.UTC)(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for offset, want := range map[int]string{7200: "0001-01-01 02:00:00", -7200: "0000-12-31 22:00:00"} {
		if got := bindZeroTime(time.FixedZone("", offset))([]any{time.Time{}}); got[0] != want {
			t.Errorf("at offset %ds: %v, want %q", offset, got[0], want)
		}
	}
}
