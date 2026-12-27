package sqladapter

import (
	"database/sql"
	"reflect"
	"slices"

	"liteorm.org/internal/typedarg"
)

// NullNilBytes returns args with each nil byte slice replaced by nil, so it binds as NULL. A
// backend whose driver binds a nil slice as an empty one calls it in its Config.Args
// function. A []byte, a named type of one, a pointer to either, and what a sql.NamedArg or
// a typedarg.Arg holds are covered; an empty slice that is not nil stays as it is. It
// returns args itself when none is nil, and never modifies it.
func NullNilBytes(args []any) []any {
	var out []any
	for i, a := range args {
		v, ok := nullNilBytes(a)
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

// nullNilBytes returns the replacement for a and true when a holds a nil byte slice, else a
// and false.
func nullNilBytes(a any) (any, bool) {
	switch v := a.(type) {
	case nil:
		return a, false
	case []byte:
		if v == nil {
			return nil, true
		}
		return a, false
	case typedarg.Arg:
		if _, ok := nullNilBytes(v.V); ok {
			v.V = nil
			return v, true
		}
		return a, false
	case sql.NamedArg:
		if _, ok := nullNilBytes(v.Value); ok {
			v.Value = nil
			return v, true
		}
		return a, false
	}
	rv := reflect.ValueOf(a)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 && rv.IsNil() {
		return nil, true
	}
	return a, false
}
