package sqladapter

import (
	"database/sql"
	"fmt"
	"reflect"

	"liteorm.org/internal/invalidarg"
	"liteorm.org/internal/typedarg"
)

// refuseText returns an error for the first of args that binds a string holds reports false
// for (see Config.HoldsText).
func refuseText(args []any, holds func(string) bool) error {
	for i, a := range args {
		if text, ok := textOf(a); ok && !holds(text) {
			return fmt.Errorf("%w: argument %d is a string that is not valid UTF-8, which this database would change; bind the bytes as a []byte", invalidarg.Err, i+1)
		}
	}
	return nil
}

// textOf returns the string that a binds: a itself, one of a named type or behind a pointer,
// and what a sql.NamedArg or a typedarg.Arg holds.
func textOf(a any) (string, bool) {
	switch v := a.(type) {
	case nil, []byte:
		return "", false
	case string:
		return v, true
	case sql.NamedArg:
		return textOf(v.Value)
	case typedarg.Arg:
		return textOf(v.V)
	}
	switch rv := reflect.ValueOf(a); rv.Kind() {
	case reflect.String:
		return rv.String(), true
	case reflect.Pointer:
		if !rv.IsNil() {
			return textOf(rv.Elem().Interface())
		}
	}
	return "", false
}
