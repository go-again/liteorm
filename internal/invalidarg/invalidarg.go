// Package invalidarg holds the sentinel behind liteorm.ErrInvalidArgument and
// the pass every backend makes over a statement's arguments before the statement
// is sent: it resolves each driver.Valuer, and refuses a value the databases
// disagree on the same way on all of them.
package invalidarg

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"

	"liteorm.org/internal/typedarg"
)

// Err is the sentinel re-exported as liteorm.ErrInvalidArgument.
var Err = errors.New("liteorm: invalid argument")

// Resolve returns args as the driver gets them: each driver.Valuer, also one
// behind a pointer or in a sql.NamedArg, is replaced by the driver.Value it
// yields, so Value runs once per argument. The value inside a typedarg.Arg is
// resolved like any other, and keeps its marks. Resolve returns args itself when
// nothing changes, and never modifies it.
//
// The driver gets the Valuer itself, and calls Value again, when it is a nil
// pointer, when Value fails or yields nil or something else than a
// driver.Value, and when native, if not nil, reports that the driver binds that
// type by more than its Value: the error, the type of a NULL and the
// conversion are then the driver's.
//
// Resolve returns an error wrapping Err for the first argument that is an
// unsigned integer above math.MaxInt64 or a floating-point NaN or infinity,
// whether given as such, behind a pointer, as a named type or by a Valuer. The
// integer is no error with the mark typedarg.Unsigned, which goes. Resolve does
// not look inside a slice. The message gives the argument's 1-based
// position and never its value.
func Resolve(args []any, native func(driver.Valuer) bool) ([]any, error) {
	out, i, refusal := resolveAll(args, native)
	if refusal != "" {
		return nil, fmt.Errorf("%w: argument %d is %s", Err, i+1, refusal)
	}
	return out, nil
}

// ResolveRow is Resolve for a row of a bulk insert: the message names the column.
func ResolveRow(columns []string, row []any, native func(driver.Valuer) bool) ([]any, error) {
	out, i, refusal := resolveAll(row, native)
	switch {
	case refusal == "":
		return out, nil
	case i < len(columns):
		return nil, fmt.Errorf("%w: the value of column %q is %s", Err, columns[i], refusal)
	}
	return nil, fmt.Errorf("%w: value %d of the row is %s", Err, i+1, refusal)
}

// resolveAll resolves args, or returns the index of the first one to refuse and
// what is wrong with it.
func resolveAll(args []any, native func(driver.Valuer) bool) (out []any, bad int, refusal string) {
	for i, a := range args {
		v, changed, refusal := resolve(a, native)
		if refusal != "" {
			return nil, i, refusal
		}
		if !changed {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = v
	}
	if out == nil {
		out = args
	}
	return out, 0, ""
}

// resolve returns what the driver gets for a and whether that differs from a,
// or says what is wrong with a.
func resolve(a any, native func(driver.Valuer) bool) (v any, changed bool, refusal string) {
	switch t := a.(type) {
	case nil, string, []byte, bool, int, int64, time.Time:
		return a, false, ""
	case sql.NamedArg:
		v, changed, refusal := resolve(t.Value, native)
		if !changed {
			return a, false, refusal
		}
		t.Value = v
		return t, true, ""
	case typedarg.Arg:
		if t.Kind == typedarg.Unsigned {
			return t.V, true, "" // its column holds the number, and the mark has done its work
		}
		v, changed, refusal := resolve(t.V, native)
		if !changed {
			return a, false, refusal
		}
		t.V = v
		return t, true, ""
	case driver.Valuer:
		if rv := reflect.ValueOf(t); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return a, false, ""
		}
		dv, err := t.Value()
		if err != nil || dv == nil {
			return a, false, ""
		}
		if refusal := kindRefusal(reflect.ValueOf(dv)); refusal != "" {
			return a, false, refusal
		}
		if !driver.IsValue(dv) || native != nil && native(t) {
			return a, false, ""
		}
		return dv, true, ""
	}
	rv := reflect.ValueOf(a)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return a, false, ""
		}
		v, changed, refusal := resolve(rv.Elem().Interface(), native)
		if !changed {
			return a, false, refusal
		}
		return v, true, ""
	}
	return a, false, kindRefusal(rv)
}

// kindRefusal says what is wrong with rv, or "" when every backend can take it.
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
