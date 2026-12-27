package scan

import (
	"database/sql"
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

// WrapsTime reports whether t, or what it points to, is a struct with an embedded time.Time
// alone that has a Scan method, and so is a column and no relation. SetTime and IsZeroTime
// take a field of it as well.
func WrapsTime(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && t.NumField() == 1 && t.Field(0).Anonymous && t.Field(0).Type == timeType &&
		reflect.PointerTo(t).Implements(scannerType)
}

// SetTime sets fv, a field of a type for which HoldsTime or WrapsTime is true, to at.
func SetTime(fv reflect.Value, at time.Time) {
	if fv.Kind() == reflect.Pointer {
		fv.Set(reflect.New(fv.Type().Elem()))
		fv = fv.Elem()
	}
	if WrapsTime(fv.Type()) {
		fv = fv.Field(0)
	}
	for _, v := range []any{at, sql.NullTime{Time: at, Valid: true}, sql.Null[time.Time]{V: at, Valid: true}} {
		if rv := reflect.ValueOf(v); rv.CanConvert(fv.Type()) {
			fv.Set(rv.Convert(fv.Type()))
			return
		}
	}
}

// IsZeroTime reports whether fv, a field of a type for which HoldsTime or WrapsTime is
// true, holds no time: a nil pointer, a NULL or the zero time.
func IsZeroTime(fv reflect.Value) bool {
	switch {
	case fv.Kind() == reflect.Pointer:
		return fv.IsNil()
	case WrapsTime(fv.Type()):
		return IsZeroTime(fv.Field(0))
	case fv.CanConvert(timeForms[1]):
		return !fv.Convert(timeForms[1]).Interface().(sql.NullTime).Valid
	case fv.CanConvert(timeForms[2]):
		return !fv.Convert(timeForms[2]).Interface().(sql.Null[time.Time]).Valid
	}
	return fv.Convert(timeType).Interface().(time.Time).IsZero()
}

// The fields stamped under GormNaming without an autocreatetime or autoupdatetime option:
// CreatedAt on create, UpdatedAt on create and update.
const (
	CreatedAtField = "CreatedAt"
	UpdatedAtField = "UpdatedAt"
)

// NamedStamp reports whether sf is stamped by its name, one of CreatedAtField and
// UpdatedAtField, where no option of its tag says otherwise: the naming is GormNaming, and
// the field an integer or a time (see StampedByName).
func NamedStamp(sf reflect.StructField) bool {
	if sf.Name != CreatedAtField && sf.Name != UpdatedAtField || ActiveNaming() != GormNaming {
		return false
	}
	t := sf.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() >= reflect.Int && t.Kind() <= reflect.Uint64 || StampedByName(sf.Type)
}

// keepsCreateTime reports whether sf holds the time its row was created: it is an
// autocreatetime field, and no autoupdatetime one.
func keepsCreateTime(sf reflect.StructField) bool {
	opts := schemaOptions(sf)
	stamps := func(key OptKey, name string) bool {
		if o, ok := opts.opts[key]; ok {
			on, _, _, _ := ParseAutoTime(opts.kind, o)
			return on
		}
		return sf.Name == name && NamedStamp(sf)
	}
	return stamps(OptAutoCreateTime, CreatedAtField) && !stamps(OptAutoUpdateTime, UpdatedAtField)
}

// StampedByName reports whether a CreatedAt or UpdatedAt field of type t is a time that a
// naming strategy stamps by the field's name: t is a type of HoldsTime or WrapsTime, and has no
// GormDataType method that says it is something else than a time or an integer, such as a
// date. What its Value method returns doesn't matter: a type that stores its time as
// milliseconds or as text is stamped as well.
func StampedByName(t reflect.Type) bool {
	if !HoldsTime(t) && !WrapsTime(t) {
		return false
	}
	says, ok := gormDataType(t)
	return !ok || slices.Contains([]string{"time", "int", "uint"}, says)
}
