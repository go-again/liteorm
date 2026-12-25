package scan

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"slices"
	"time"
)

// timeForms are the types that hold a time as it is. A type defined over one of them
// holds one too.
var timeForms = []reflect.Type{timeType, reflect.TypeFor[sql.NullTime](), reflect.TypeFor[sql.Null[time.Time]]()}

// HoldsTime reports whether SetTime can store a time in a field of type t: time.Time,
// sql.NullTime, sql.Null[time.Time], a type defined over one of them, or a pointer to one.
func HoldsTime(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && slices.ContainsFunc(timeForms, func(form reflect.Type) bool { return form.ConvertibleTo(t) })
}

// HoldsNoTime reports whether a field of type t, for which HoldsTime is true, can hold no
// time at all, which is what its zero value then means: it is any but a plain time.
func HoldsNoTime(t reflect.Type) bool {
	return t.Kind() == reflect.Pointer || !timeType.ConvertibleTo(t)
}

// SetTime sets fv, a field of a type for which HoldsTime is true, to at.
func SetTime(fv reflect.Value, at time.Time) {
	if fv.Kind() == reflect.Pointer {
		fv.Set(reflect.New(fv.Type().Elem()))
		fv = fv.Elem()
	}
	for _, v := range []any{at, sql.NullTime{Time: at, Valid: true}, sql.Null[time.Time]{V: at, Valid: true}} {
		if rv := reflect.ValueOf(v); rv.CanConvert(fv.Type()) {
			fv.Set(rv.Convert(fv.Type()))
			return
		}
	}
}

// IsZeroTime reports whether fv, a field of a type for which HoldsTime is true, holds no
// time: a nil pointer, a NULL or the zero time.
func IsZeroTime(fv reflect.Value) bool {
	switch {
	case fv.Kind() == reflect.Pointer:
		return fv.IsNil()
	case fv.CanConvert(timeForms[1]):
		return !fv.Convert(timeForms[1]).Interface().(sql.NullTime).Valid
	case fv.CanConvert(timeForms[2]):
		return !fv.Convert(timeForms[2]).Interface().(sql.Null[time.Time]).Valid
	}
	return fv.Convert(timeType).Interface().(time.Time).IsZero()
}

// StoresTime reports whether a column whose field has type t holds times: t is one of the
// types of HoldsTime and doesn't say that it is stored as anything else, by a GormDataType
// method, which says "time" for a time, or by a Value method that turns the zero value
// into a value of another type.
func StoresTime(t reflect.Type) bool {
	if !HoldsTime(t) {
		return false
	}
	v := reflect.New(derefType(t)).Interface()
	if d, ok := v.(interface{ GormDataType() string }); ok {
		return d.GormDataType() == "time"
	}
	if c, ok := v.(driver.Valuer); ok {
		if out, err := c.Value(); err == nil && out != nil {
			return reflect.TypeOf(out).ConvertibleTo(timeType)
		}
	}
	return true
}

// ColumnGoType is GoTypeName for the type of the column that a field of type t is stored
// in: the columns of a type defined over a time are those of the time itself.
func ColumnGoType(t reflect.Type) string {
	if StoresTime(t) {
		return "time.Time"
	}
	return GoTypeName(t)
}
