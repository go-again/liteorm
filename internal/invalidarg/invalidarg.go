// Package invalidarg holds the sentinel behind liteorm.ErrInvalidArgument and
// the check every backend runs on a statement's arguments before the statement
// is sent, so a value the databases disagree on is refused the same way on all
// of them.
package invalidarg

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"reflect"
	"time"
)

// Err is the sentinel re-exported as liteorm.ErrInvalidArgument.
var Err = errors.New("liteorm: invalid argument")

// Check returns an error wrapping Err for the first argument that is an
// unsigned integer above math.MaxInt64 or a floating-point NaN or infinity. It
// looks through a pointer, a sql.NamedArg and a driver.Valuer, and at a named
// type's underlying kind; it does not look inside a slice. The message gives
// the argument's 1-based position and never its value.
func Check(args []any) error {
	for i, a := range args {
		if r := refusal(a); r != "" {
			return fmt.Errorf("%w: argument %d is %s", Err, i+1, r)
		}
	}
	return nil
}

// CheckRow is Check for a row of a bulk insert: the message names the column.
func CheckRow(columns []string, row []any) error {
	for i, a := range row {
		if r := refusal(a); r != "" {
			if i < len(columns) {
				return fmt.Errorf("%w: the value of column %q is %s", Err, columns[i], r)
			}
			return fmt.Errorf("%w: value %d of the row is %s", Err, i+1, r)
		}
	}
	return nil
}

// refusal says what is wrong with a, or "" when every backend can take it.
func refusal(a any) string {
	switch v := a.(type) {
	case nil, string, []byte, bool, int, int64, time.Time:
		return ""
	case sql.NamedArg:
		return refusal(v.Value)
	case driver.Valuer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return ""
		}
		dv, err := v.Value()
		if err != nil || dv == nil {
			return "" // the driver reports the error
		}
		return kindRefusal(reflect.ValueOf(dv))
	}
	rv := reflect.ValueOf(a)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		return refusal(rv.Elem().Interface())
	}
	return kindRefusal(rv)
}

func kindRefusal(rv reflect.Value) string {
	switch rv.Kind() {
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		if rv.Uint() > math.MaxInt64 {
			return "an unsigned integer above the largest signed 64-bit integer"
		}
	case reflect.Float32, reflect.Float64:
		switch f := rv.Float(); {
		case math.IsNaN(f):
			return "NaN"
		case math.IsInf(f, 0):
			return "infinite"
		}
	}
	return ""
}
