package sqladapter

import (
	"database/sql/driver"
	"slices"
	"time"

	"liteorm.org/internal/typedarg"
)

// WallClockText returns args with each argument marked as a wall clock replaced
// by its date and time of day as text without a zone. A backend whose driver
// converts every time.Time to a zone calls it in its Config.Args function, with
// KeepMarks as its Config.Native. It returns args itself when none is marked, and
// never modifies it.
func WallClockText(args []any) []any {
	var out []any
	for i, a := range args {
		t, ok := typedarg.WallClockOf(a)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = t.Format(typedarg.WallClockLayout)
	}
	if out == nil {
		return args
	}
	return out
}

// DateText returns args with each time marked for a DATE column replaced by the date it shows,
// as text, in whatever zone it is. Like WallClockText, which it goes before, it needs KeepMarks
// and never modifies args.
func DateText(args []any) []any {
	var out []any
	for i, a := range args {
		m, _ := a.(typedarg.Arg)
		t, ok := m.V.(time.Time)
		if !ok || m.Kind != typedarg.Date {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = t.Format(time.DateOnly)
	}
	if out == nil {
		return args
	}
	return out
}

// KeepMarks is a Config.Native function that passes a marked argument to
// Config.Args with its mark.
func KeepMarks(v driver.Valuer) bool {
	_, ok := v.(typedarg.Arg)
	return ok
}
