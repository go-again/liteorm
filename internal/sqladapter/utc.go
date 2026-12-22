package sqladapter

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"slices"
	"time"
)

// UTCTimes is a Config.Args function that binds every time.Time argument in
// UTC, in each form RewriteTimes finds one. A backend whose time columns keep
// no zone, or whose driver writes the zone in a form it cannot read back, uses
// it so a stored time is the instant's UTC wall clock and a filter on the same
// instant in any zone binds the same value. It copies args only when it changes
// one.
func UTCTimes(args []any) []any {
	return RewriteTimes(args, func(t time.Time) (any, bool) { return t.UTC(), t.Location() != time.UTC })
}

// RewriteTimes returns args with each argument that binds a time.Time replaced
// by what rewrite returns for that time, where rewrite reports true: a
// time.Time, a non-nil *time.Time, a sql.NamedArg holding one, or a
// driver.Valuer whose value is one (such as sql.NullTime). It returns args
// itself when nothing changes, and never modifies it.
func RewriteTimes(args []any, rewrite func(time.Time) (any, bool)) []any {
	var out []any
	for i, a := range args {
		v, ok := rewriteTime(a, rewrite)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = v
	}
	if out == nil {
		return args
	}
	return out
}

// rewriteTime returns the replacement for a and true when a binds a time.Time
// that rewrite changes, else a and false.
func rewriteTime(a any, rewrite func(time.Time) (any, bool)) (any, bool) {
	switch v := a.(type) {
	case time.Time:
		if r, ok := rewrite(v); ok {
			return r, true
		}
	case *time.Time:
		if v == nil {
			return a, false
		}
		if r, ok := rewrite(*v); ok {
			return r, true
		}
	case sql.NamedArg:
		r, ok := rewriteTime(v.Value, rewrite)
		if !ok {
			return a, false
		}
		v.Value = r
		return v, true
	case driver.Valuer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return a, false
		}
		dv, err := v.Value()
		if err != nil {
			return a, false
		}
		if t, ok := dv.(time.Time); ok {
			if r, ok := rewrite(t); ok {
				return r, true
			}
		}
	}
	return a, false
}
