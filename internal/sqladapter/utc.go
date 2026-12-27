package sqladapter

import (
	"database/sql"
	"reflect"
	"slices"
	"time"

	"liteorm.org/internal/typedarg"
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
// time.Time, a pointer to one, a typedarg.Arg holding either, which keeps its
// mark when its replacement is a time.Time, or a sql.NamedArg holding any of
// these. A driver.Valuer whose value is a time (such as sql.NullTime) reaches a
// Config.Args function as that time. An argument marked as a wall clock stays as
// it is (see WallClockText). It returns args itself when nothing changes, and
// never modifies it.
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
	case typedarg.Arg:
		if v.WallClock {
			return a, false
		}
		r, ok := rewriteTime(v.V, rewrite)
		if !ok {
			return a, false
		}
		if t, ok := r.(time.Time); ok {
			v.V = t
			return v, true
		}
		return r, true
	case sql.NamedArg:
		r, ok := rewriteTime(v.Value, rewrite)
		if !ok {
			return a, false
		}
		v.Value = r
		return v, true
	default:
		rv := reflect.ValueOf(a)
		if rv.Kind() != reflect.Pointer || rv.IsNil() {
			return a, false
		}
		if r, ok := rewriteTime(rv.Elem().Interface(), rewrite); ok {
			return r, true
		}
	}
	return a, false
}
