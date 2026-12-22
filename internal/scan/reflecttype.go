package scan

import (
	"database/sql"
	"reflect"
	"strings"
	"time"
)

var timeType = reflect.TypeFor[time.Time]()

// nullGoTypes are the canonical names of the database/sql.Null* wrappers.
var nullGoTypes = map[reflect.Type]string{
	reflect.TypeFor[sql.NullTime]():    "time.Time",
	reflect.TypeFor[sql.NullString]():  "string",
	reflect.TypeFor[sql.NullInt64]():   "int64",
	reflect.TypeFor[sql.NullInt32]():   "int64",
	reflect.TypeFor[sql.NullInt16]():   "int64",
	reflect.TypeFor[sql.NullByte]():    "int64",
	reflect.TypeFor[sql.NullBool]():    "bool",
	reflect.TypeFor[sql.NullFloat64](): "float64",
}

// derefType returns the type t points to through any number of pointers, or t
// itself.
func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// GoTypeName maps a struct field's reflect.Type to a canonical Go type name,
// collapsing the database/sql.Null* wrappers and []byte. A generic sql.Null[T]
// takes the name of T. Shared by the orm schema builder and the gen codegen so
// the two agree on type names.
func GoTypeName(t reflect.Type) string {
	t = derefType(t)
	if t.PkgPath() == "database/sql" && strings.HasPrefix(t.Name(), "Null[") {
		return GoTypeName(t.Field(0).Type)
	}
	if name, ok := nullGoTypes[t]; ok {
		return name
	}
	switch {
	case t == timeType:
		return "time.Time"
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return "[]byte"
	}
	return t.Kind().String()
}

// TableNameOf returns t's TableName() method result if it has one (value or
// pointer receiver), else the default table name for the type name under the
// process-wide naming strategy (see Naming.Table).
func TableNameOf(t reflect.Type) string {
	if tn, ok := reflect.TypeAssert[interface{ TableName() string }](reflect.New(t)); ok {
		return tn.TableName()
	}
	return ActiveNaming().Table(t.Name())
}
