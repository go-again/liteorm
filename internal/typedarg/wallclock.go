package typedarg

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// WallClockLayout is how a wall clock is written as text: no zone, and as many
// fractional digits as it has.
const WallClockLayout = "2006-01-02 15:04:05.999999999"

// MarkWallClock returns v, a value for a column that holds the wall clock of
// zone, marked with k and WallClock and put in zone. The zero time stays as it
// is, since its wall clock in a zone west of UTC would be before the first day a
// column can hold. A value that does not bind as a time is marked as Mark does.
func MarkWallClock(k Kind, zone *time.Location, v any) any {
	dv, err := driver.DefaultParameterConverter.ConvertValue(v)
	if err != nil {
		return v
	}
	t, ok := dv.(time.Time)
	if !ok {
		return Mark(k, v)
	}
	if t.IsZero() {
		t = time.Time{}
	} else {
		t = t.In(zone)
	}
	return Arg{Kind: k, V: t, WallClock: true}
}

// WallClockOf returns the date and time of day a binds, as a time in UTC, for an
// argument marked WallClock.
func WallClockOf(a any) (t time.Time, ok bool) {
	m, ok := a.(Arg)
	if !ok || !m.WallClock {
		return time.Time{}, false
	}
	t, ok = m.V.(time.Time)
	return Reinterpret(t, time.UTC), ok
}

// Reinterpret returns the time that shows t's date and time of day in loc.
func Reinterpret(t time.Time, loc *time.Location) time.Time {
	year, month, day := t.Date()
	hour, minute, sec := t.Clock()
	return time.Date(year, month, day, hour, minute, sec, t.Nanosecond(), loc)
}

// WallClockScanner is a scan destination that takes the date and time of day a
// column without a zone holds and puts them in a zone itself. A backend gives it
// the time as the driver read it, not converted to a zone of its own, and
// refuses a column that has a zone (ZonedColumnError), whose date and time of
// day depend on the connection.
type WallClockScanner interface {
	sql.Scanner
	ScansWallClock()
}

// OwnScanner is a scan destination of LiteORM whose Scan runs none of the caller's code, so
// that it can't panic with it.
type OwnScanner interface {
	sql.Scanner
	ScansItself()
}

// ZonedColumnError is the error of reading column, of a type with a zone, into a
// WallClockScanner.
func ZonedColumnError(column, sqlType string) error {
	return fmt.Errorf("liteorm: column %q is a %s, which has a zone, so its field can't have a tz option", column, sqlType)
}
