package sqladapter

import (
	"reflect"
	"slices"
	"time"
)

// scanTextTimes scans the current row again after a scan of it has failed, reading text
// into the destinations that hold a time as Config.TextTime says. It returns failed, the
// error of the first scan, when a text holds no time, the error of the second when that
// could not read another column, and the error of the rows when they have ended in between,
// with their context. Later rows are read this way at once.
func (r *rowsAdapter) scanTextTimes(dest []any, failed error) error {
	out, ok := r.textTimeDests(dest)
	if !ok {
		return failed
	}
	if err := r.scanRow(out, true); err != nil {
		if why := r.norm(r.rows.Err()); why != nil {
			return why
		}
		if slices.ContainsFunc(out, func(d any) bool { t, ok := d.(*textTimeDest); return ok && t.failed }) {
			return failed
		}
		return err
	}
	r.textTimes = true
	return nil
}

// textTimeDests returns dest with each destination that holds a time wrapped in a
// textTimeDest, and whether there is one.
func (r *rowsAdapter) textTimeDests(dest []any) ([]any, bool) {
	var out []any
	for i, d := range dest {
		if !holdsTime(d) {
			continue
		}
		if out == nil {
			out = slices.Clone(dest)
		}
		out[i] = &textTimeDest{dest: d, read: r.textTime}
	}
	return out, out != nil
}

var timeType = reflect.TypeFor[time.Time]()

// holdsTime reports whether dest takes a time.Time and nothing else: a pointer to one,
// through further pointers and sql.Null wrappers, or a scanner of wall clocks.
func holdsTime(dest any) bool {
	if scansWallClock(dest) {
		return true
	}
	t := reflect.TypeOf(dest)
	if t == nil || t.Kind() != reflect.Pointer {
		return false
	}
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		} else if t.Kind() == reflect.Struct && t.PkgPath() == "database/sql" && t.NumField() == 2 && t.Field(1).Name == "Valid" {
			t = t.Field(0).Type // of sql.NullTime or sql.Null
		} else {
			break
		}
	}
	return t.Kind() == reflect.Struct && t.ConvertibleTo(timeType) && !reflect.PointerTo(t).Implements(scannerType)
}

// textTimeDest is a scan destination that stores the time a text holds in dest, and any
// other value as it is.
type textTimeDest struct {
	dest any
	read func(text string, wallClock bool) (time.Time, bool)
	// failed: dest didn't take the value
	failed bool
}

func (d *textTimeDest) Scan(src any) error {
	text, ok := src.(string)
	if b, isBytes := src.([]byte); isBytes {
		text, ok = string(b), true
	}
	if ok {
		if t, ok := d.read(text, scansWallClock(d.dest)); ok {
			src = t
		}
	}
	err := store(d.dest, src)
	d.failed = err != nil
	return err
}
