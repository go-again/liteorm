package sqladapter

import (
	"database/sql/driver"
	"slices"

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

// KeepMarks is a Config.Native function that passes a marked argument to
// Config.Args with its mark.
func KeepMarks(v driver.Valuer) bool {
	_, ok := v.(typedarg.Arg)
	return ok
}
