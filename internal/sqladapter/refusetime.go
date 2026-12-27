package sqladapter

import (
	"database/sql"
	"fmt"
	"reflect"
	"time"

	"liteorm.org/internal/invalidarg"
	"liteorm.org/internal/typedarg"
)

// refuseTimes returns an error for the first of args that is a time holds reports false
// for (see Config.HoldsTime).
func refuseTimes(args []any, holds func(time.Time, typedarg.Arg) bool) error {
	for i, a := range args {
		if n, ok := a.(sql.NamedArg); ok {
			a = n.Value
		}
		mark, ok := a.(typedarg.Arg)
		if ok {
			a = mark.V
			if wall, ok := typedarg.WallClockOf(mark); ok {
				a = wall
			}
		}
		for rv := reflect.ValueOf(a); rv.Kind() == reflect.Pointer && !rv.IsNil(); rv = reflect.ValueOf(a) {
			a = rv.Elem().Interface()
		}
		if t, ok := a.(time.Time); ok && !holds(t, mark) {
			return fmt.Errorf("%w: argument %d is a time in a year this database does not store", invalidarg.Err, i+1)
		}
	}
	return nil
}
