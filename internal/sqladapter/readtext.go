package sqladapter

import (
	"database/sql"
	"reflect"
	"strings"
)

// takesText reports whether a scan destination of type t, a pointer, gets the text of
// a column that Config.ReadText names: a string or a sql.Scanner, itself or through
// pointers, unless keep, which may be nil, says that the Scanner gets the bytes. A sql.Null
// gets what the type it holds would.
func takesText(t reflect.Type, keep func(reflect.Type) bool) bool {
	if t == nil || t.Kind() != reflect.Pointer {
		return false
	}
	e := t.Elem()
	if e.PkgPath() == nullType.PkgPath() && strings.HasPrefix(e.Name(), "Null[") {
		return takesText(reflect.PointerTo(e.Field(0).Type), keep)
	}
	if t.Implements(scannerType) {
		return keep == nil || !keep(e)
	}
	return e.Kind() == reflect.String || takesText(e, keep)
}

var nullType = reflect.TypeFor[sql.NullString]()

// textDest is a scan destination that stores the text of the []byte it is given in
// dest.
type textDest struct {
	dest any
	text func([]byte) string
}

func (d textDest) Scan(src any) error {
	if b, ok := src.([]byte); ok {
		src = d.text(b)
	}
	return store(d.dest, src)
}
