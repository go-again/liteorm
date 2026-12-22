package sqladapter

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"slices"
	"time"
)

// UTCTimes is a Config.Args function that binds every time.Time argument in
// UTC: a time.Time, a non-nil *time.Time, a sql.NamedArg holding one, or a
// driver.Valuer whose value is one (such as sql.NullTime). A backend whose time
// columns keep no zone, or whose driver writes the zone in a form it cannot read
// back, uses it so a stored time is the instant's UTC wall clock and a filter
// on the same instant in any zone binds the same value. It copies args only
// when it changes one.
func UTCTimes(args []any) []any {
	var out []any
	for i, a := range args {
		u, ok := utcTime(a)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = u
	}
	if out == nil {
		return args
	}
	return out
}

// utcTime returns a's time in UTC and true when a binds a time.Time that is
// not already in UTC, else a and false.
func utcTime(a any) (any, bool) {
	switch v := a.(type) {
	case time.Time:
		return v.UTC(), v.Location() != time.UTC
	case *time.Time:
		if v == nil {
			return a, false
		}
		return utcTime(*v)
	case sql.NamedArg:
		u, ok := utcTime(v.Value)
		if !ok {
			return a, false
		}
		v.Value = u
		return v, true
	case driver.Valuer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return a, false
		}
		dv, err := v.Value()
		if err != nil {
			return a, false
		}
		if t, ok := dv.(time.Time); ok && t.Location() != time.UTC {
			return t.UTC(), true
		}
	}
	return a, false
}
