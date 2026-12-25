package scan

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// ColumnGoType returns the canonical Go type name (see GoTypeName) that decides the type
// of the column a field of type t is stored in, when nothing names that column type. It is
// the name of what t's Value method returns, where that can be told (see valueGoType) and
// t can read it back; else that of the kind a GormDataType method names, such as "int" or
// "bytes"; else time.Time for a type defined over a time, and the name of t's own kind for
// any other. A name of the same storage class as t's own kind is t's own, so an int8 stays
// one.
func ColumnGoType(t reflect.Type) string {
	base := derefType(t)
	if isNullWrapper(base) {
		if name, ok := nullGoTypes[base]; ok {
			return name
		}
		return ColumnGoType(base.Field(0).Type)
	}
	own := GoTypeName(base)
	if HoldsTime(base) {
		own = "time.Time"
	}
	stored, v, ok := valueGoType(t)
	if !ok {
		says, has := gormDataType(t)
		switch stored, ok = gormGoTypes[says]; {
		case ok:
		case has && own == "time.Time":
			return GoTypeName(base) // something else than a time
		default:
			return own
		}
	}
	a, b := goclass.Of(own), goclass.Of(stored)
	switch {
	case a == b || a.Integer() && b.Integer():
		return own
	case a == goclass.Text && v != nil && !readsBack(base, v):
		return own // a column of text gives every value back as text, which t may be able to read
	}
	return stored
}

// StoresLongText reports whether a field of type t, whose column ColumnGoType gives, holds
// text of any length: t is a slice or a map whose Value method returns text, such as JSON,
// or a struct whose Value returns the bytes of one.
func StoresLongText(t reflect.Type) bool {
	t = nullBase(t)
	if !reflect.PointerTo(t).Implements(valuerType) || goclass.Of(ColumnGoType(t)) != goclass.Text {
		return false
	}
	return t.Kind() == reflect.Slice || t.Kind() == reflect.Map || t.Kind() == reflect.Struct && returnsBytes(t)
}

// valueGoType returns what the Value method of t returns and its canonical Go type name, by
// calling it: for the zero value and, when that yields NULL, an error or a panic, for a
// value filled with ones (see fill), since the zero value often stands for NULL. ok is
// false when t has no Value method a driver would call, or when neither call tells. A type
// is asked once in the life of the process.
//
// Bytes count as text when they are the text of something, such as the JSON of a struct,
// except those of a type that is itself a slice of bytes.
func valueGoType(t reflect.Type) (name string, v driver.Value, ok bool) {
	for t.Kind() == reflect.Pointer && !t.Implements(valuerType) {
		t = t.Elem()
	}
	if !t.Implements(valuerType) {
		return "", nil, false
	}
	if s, asked := storedValues.Load(t); asked {
		s := s.(storedValue)
		return s.goType, s.value, s.ok
	}
	name, v, ok = askValue(derefType(t))
	storedValues.Store(t, storedValue{name, v, ok})
	return name, v, ok
}

// storedValues holds what valueGoType found, a storedValue for each reflect.Type.
var storedValues sync.Map

type storedValue struct {
	goType string
	value  driver.Value
	ok     bool
}

// askValue calls Value for valueGoType, on base, a type that isn't a pointer.
func askValue(base reflect.Type) (name string, v driver.Value, ok bool) {
	for _, filled := range []bool{false, true} {
		p := reflect.New(base)
		if filled {
			fill(p.Elem())
		}
		out := callValue(p)
		b, isBytes := out.([]byte)
		switch {
		case !isBytes:
			if out == nil {
				continue
			}
			return GoTypeName(reflect.TypeOf(out)), out, true
		case base.Kind() == reflect.Slice && base.Elem().Kind() == reflect.Uint8:
			return "[]byte", out, true
		case len(b) == 0:
			continue
		case isText(b):
			return "string", out, true
		}
		return "[]byte", out, true
	}
	return "", nil, false
}

// returnsBytes reports whether the Value method of t returns bytes, as far as valueGoType
// can tell.
func returnsBytes(t reflect.Type) bool {
	_, v, _ := valueGoType(t)
	_, ok := v.([]byte)
	return ok
}

// callValue returns what the Value method of v, a pointer to a value, returns, and nil
// when it fails.
func callValue(v reflect.Value) (out driver.Value) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	out, err := v.Interface().(driver.Valuer).Value()
	if err != nil {
		return nil
	}
	return out
}

// readsBack reports whether t, a type with the value v in a column, can read it. A type that
// doesn't scan itself is left to the driver. A bool has to be read from an integer too,
// which is what some servers keep it as.
func readsBack(t reflect.Type, v driver.Value) (ok bool) {
	sc, scans := reflect.TypeAssert[sql.Scanner](reflect.New(t))
	if !scans {
		return true
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	if v, err := driver.DefaultParameterConverter.ConvertValue(v); err != nil || sc.Scan(v) != nil {
		return false
	}
	_, isBool := v.(bool)
	return !isBool || sc.Scan(int64(1)) == nil
}

// fill gives v, a zero value, one that doesn't stand for NULL: true, 1, "1", an array of
// them, the bytes of an empty JSON object, and a struct with a Valid field set.
func fill(v reflect.Value) {
	switch k := v.Kind(); {
	case k == reflect.Bool:
		v.SetBool(true)
	case v.CanInt():
		v.SetInt(1)
	case v.CanUint():
		v.SetUint(1)
	case v.CanFloat():
		v.SetFloat(1)
	case k == reflect.String:
		v.SetString("1")
	case k == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8:
		v.Set(reflect.ValueOf([]byte("{}")).Convert(v.Type()))
	case k == reflect.Array:
		for i := range v.Len() {
			fill(v.Index(i))
		}
	case k == reflect.Struct:
		if sf, ok := v.Type().FieldByName("Valid"); ok && sf.IsExported() && sf.Type.Kind() == reflect.Bool {
			if f, err := v.FieldByIndexErr(sf.Index); err == nil && f.CanSet() {
				f.SetBool(true)
			}
		}
	}
}

// isText reports whether b reads as text: UTF-8 without control characters but those of a
// line's layout.
func isText(b []byte) bool {
	return utf8.Valid(b) && !slices.ContainsFunc([]rune(string(b)), func(r rune) bool {
		return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r)
	})
}

// gormGoTypes are the canonical Go type names of the kinds a GormDataType method can name.
var gormGoTypes = map[string]string{
	"bool": "bool", "int": "int64", "uint": "uint64", "float": "float64", "string": "string", "time": "time.Time", "bytes": "[]byte",
}

// gormDataType returns what the GormDataType method of t returns, and whether it has one.
func gormDataType(t reflect.Type) (says string, ok bool) {
	d, ok := reflect.TypeAssert[interface{ GormDataType() string }](reflect.New(derefType(t)))
	if !ok {
		return "", false
	}
	return d.GormDataType(), true
}

// UnheardGormType returns why the column of a field of type t may be another than the one
// gorm gives it, for a type whose methods name one, or "" when it has no such method, or
// one that names the kind of value the column holds here too.
func UnheardGormType(t reflect.Type) string {
	if _, ok := reflect.PointerTo(derefType(t)).MethodByName("GormDBDataType"); ok {
		return "GormDBDataType"
	}
	says, ok := gormDataType(t)
	if !ok || says == "date" || goclass.Of(gormGoTypes[says]) == goclass.Of(ColumnGoType(t)) && gormGoTypes[says] != "" {
		return ""
	}
	return "GormDataType, " + strconv.Quote(says)
}

// columnTypeChooser is implemented by a dialect that has a field of its own in
// dialect.ColumnTypes.
type columnTypeChooser interface {
	ChooseColumnType(types dialect.ColumnTypes) string
}

// NamedColumnType returns the column type t names for d: what the ColumnTypes method of a
// dialect.ColumnTyper gives, or DATE, which every database has, for a type that says it
// holds a date (see holdsDate). It is "" when t names none.
func NamedColumnType(d dialect.Dialect, t reflect.Type) string {
	if !reflect.PointerTo(nullBase(t)).Implements(columnTyperType) {
		if holdsDate(t) {
			return "DATE"
		}
		return ""
	}
	c, ok := d.(columnTypeChooser)
	if !ok {
		return ""
	}
	return c.ChooseColumnType(reflect.New(nullBase(t)).Interface().(dialect.ColumnTyper).ColumnTypes())
}

// NamesColumnType reports whether NamedColumnType names a type for t on any dialect.
func NamesColumnType(t reflect.Type) bool {
	return reflect.PointerTo(nullBase(t)).Implements(columnTyperType) || holdsDate(t)
}

var columnTyperType = reflect.TypeFor[dialect.ColumnTyper]()

// holdsDate reports whether t says that it holds a calendar date: its GormDataType is
// "date", or it has the DateValue method by which pgx knows a date. Its Value returns a time
// like that of a type with a time of day, but a column with a zone could give another day
// back.
func holdsDate(t reflect.Type) bool {
	base := nullBase(t)
	if says, _ := gormDataType(base); says == "date" {
		return true
	}
	m, ok := base.MethodByName("DateValue")
	return ok && m.Type.NumIn() == 1 && m.Type.NumOut() == 2
}
