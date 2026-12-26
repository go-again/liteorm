package sqlite

import (
	"cmp"
	"net/url"
	"strings"
	"time"

	gosqlite "gosqlite.org"
)

// textZone is what the _timezone parameter of a session says, for the times the driver
// leaves in text.
type textZone struct {
	loc   *time.Location // nil without the parameter: a time without an offset is in UTC
	known bool           // whether the parameters are known at all
}

// zoneOf returns the zone the parameters of a database opened in-process name.
func zoneOf(params url.Values) textZone {
	name := params.Get(gosqlite.FlagTimezone)
	if name == "" && !params.Has(gosqlite.FlagTimezone) {
		if name = params.Get(gosqlite.FlagLoc); strings.EqualFold(name, "auto") {
			name = "Local"
		}
	}
	if name == "" {
		return textZone{known: true}
	}
	loc, err := time.LoadLocation(name)
	return textZone{loc: loc, known: err == nil}
}

// The layouts of a time in text, as the driver reads them from a column declared to hold
// one: that of time.Time.String, which it writes, and those of SQLite's own functions.
var (
	offsetLayouts = []string{"2006-01-02 15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999Z07:00"}
	plainLayouts  = []string{
		"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02",
	}
)

// read is the sqladapter.Config.TextTime function. SQLite tells the declared type of a
// column but not of an expression, so the driver returns max(at) as the text it is stored
// as, where it returns a time for at itself. The result is the one the driver has for the
// column. A text without an offset is a time only for a session whose zone is known, and
// as a wall clock.
func (z textZone) read(text string, wallClock bool) (time.Time, bool) {
	if text, _, _ = strings.Cut(text, " m="); strings.Count(text, " ") == 3 {
		stamp := text[:strings.LastIndexByte(text, ' ')] // the name of the zone may be any text
		t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700", stamp)
		if err != nil {
			return time.Time{}, false
		}
		if named, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", text); err == nil && named.Equal(t) {
			t = named
		}
		return z.in(t), true
	}
	for _, layout := range offsetLayouts {
		if t, err := time.Parse(layout, text); err == nil {
			return z.in(t), true
		}
	}
	if !z.known && !wallClock {
		return time.Time{}, false
	}
	loc := cmp.Or(z.loc, time.UTC)
	text, utc := strings.CutSuffix(text, "Z")
	if utc {
		loc = time.UTC
	}
	for _, layout := range plainLayouts {
		if t, err := time.ParseInLocation(layout, text, loc); err == nil {
			return z.in(t), true
		}
	}
	return time.Time{}, false
}

// in returns t in the session's zone, if it has one.
func (z textZone) in(t time.Time) time.Time {
	if z.loc == nil {
		return t
	}
	return t.In(z.loc)
}
