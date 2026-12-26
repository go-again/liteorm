package scan

import (
	"errors"
	"fmt"
	"reflect"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// argKind returns the kind d gives the values of column col, by the type
// of the column.
func (p *plan) argKind(d dialect.Dialect, col string) typedarg.Kind {
	if !p.marks {
		return typedarg.None
	}
	i, ok := p.byDB[col]
	if !ok {
		return typedarg.None
	}
	return p.fields[i].argKind(d)
}

// markArg returns v, a value of column col, marked for the type of the column
// and put in the zone its field declares.
func (p *plan) markArg(d dialect.Dialect, col string, v any) any {
	if i, ok := p.byDB[col]; ok {
		return p.fields[i].mark(d, v)
	}
	return v
}

// mark marks each of vals, the values of the columns cols, in place.
func (p *plan) mark(d dialect.Dialect, cols []string, vals []any) {
	if _, ok := d.(typedarg.Typer); !p.zoned && (!ok || !p.marks) {
		return
	}
	for i, c := range cols {
		vals[i] = p.markArg(d, c, vals[i])
	}
}

// ArgKind returns the kind d gives the values of T's column col, by the column
// type its field declares with `type:`, else by whether it stores bytes;
// typedarg.None when T has no such column.
func ArgKind[T any](d dialect.Dialect, col string) typedarg.Kind {
	return ArgKindOf(d, reflect.TypeFor[T](), col)
}

// ArgKindOf is ArgKind for a model type known only at runtime.
func ArgKindOf(d dialect.Dialect, t reflect.Type, col string) typedarg.Kind {
	return planForType(t).argKind(d, col)
}

// MarkArg returns v, a value compared with or stored in T's column col, marked
// for the type of the column and the zone its field declares. It applies no codec.
func MarkArg[T any](d dialect.Dialect, col string, v any) any {
	return planFor[T]().markArg(d, col, v)
}

// MarkArgOf is MarkArg for a model type known only at runtime.
func MarkArgOf(d dialect.Dialect, t reflect.Type, col string, v any) any {
	return planForType(t).markArg(d, col, v)
}

// MarkArgs is MarkArg for one value per column of cols; it returns a new slice.
func MarkArgs[T any](d dialect.Dialect, cols []string, vals []any) []any {
	return MarkRowOf(d, reflect.TypeFor[T](), cols, vals)
}

// MarkRowOf is MarkArgs for a model type known only at runtime.
func MarkRowOf(d dialect.Dialect, t reflect.Type, cols []string, vals []any) []any {
	out := make([]any, len(vals))
	copy(out, vals)
	planForType(t).mark(d, cols[:len(vals)], out)
	return out
}

// MarkArgsOf returns vals, each a value compared with or stored in column col of
// the struct type t, marked for the column type and the zone its field declares.
// It returns vals itself when there is nothing to mark, and never modifies it.
func MarkArgsOf(d dialect.Dialect, t reflect.Type, col string, vals []any) []any {
	p := planForType(t)
	i, ok := p.byDB[col]
	if !ok || p.fields[i].zone == nil && p.argKind(d, col) == typedarg.None {
		return vals
	}
	out := make([]any, len(vals))
	for j, v := range vals {
		out[j] = p.markArg(d, col, v)
	}
	return out
}

// valueFamily groups the Go types whose values one column type holds.
type valueFamily uint8

const (
	// familyUnknown is a type that says nothing about what it binds: an
	// interface, or one that converts itself with Scan or Value.
	familyUnknown valueFamily = iota
	familyBool
	familyString
	familyInteger
	familyFloat
	familyTime
	familyBytes
	familyOther // a struct, map, slice or array
)

// familyOf returns the family of t: through pointers and the sql.Null wrappers,
// and by the underlying type of a named one.
func familyOf(t reflect.Type) valueFamily {
	t = nullBase(t)
	switch {
	case t == timeType:
		return familyTime
	case implementsScannerOrValuer(t):
		return familyUnknown
	}
	switch k := t.Kind(); {
	case k == reflect.Interface:
		return familyUnknown
	case k == reflect.Bool:
		return familyBool
	case k == reflect.String:
		return familyString
	case isIntKind(k), k == reflect.Uintptr:
		return familyInteger
	case k == reflect.Float32, k == reflect.Float64:
		return familyFloat
	case k == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return familyBytes
	case k == reflect.Struct && t.ConvertibleTo(timeType):
		return familyTime
	}
	return familyOther
}

// KindsMatch reports whether a value of type v can belong in a column whose
// field has type field. They clash when one is a bool, a string, an integer, a
// float, a time, bytes or a composite and the other is another of these. Integer
// width and signedness don't matter, and an integer matches a float field, which
// holds it. A type that converts itself (driver.Valuer, sql.Scanner) or is an
// interface matches anything.
func KindsMatch(v, field reflect.Type) bool {
	if v == field {
		return true
	}
	vf, ff := familyOf(v), familyOf(field)
	return vf == ff || vf == familyUnknown || ff == familyUnknown || vf == familyInteger && ff == familyFloat
}

// IsNumeric reports whether t, through pointers and the sql.Null wrappers, is an
// integer or a float, or a type KindsMatch can't tell.
func IsNumeric(t reflect.Type) bool {
	f := familyOf(t)
	return f == familyInteger || f == familyFloat || f == familyUnknown
}

// isNullWrapper reports whether t is one of the sql.Null types: a struct of a
// value and whether it is valid, in that order.
func isNullWrapper(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == sqlPkg && t.NumField() == 2 && t.Field(1).Name == "Valid"
}

// sqlPkg is the package of the sql.Null types.
const sqlPkg = "database/sql"

// nullBase returns the type t holds through any pointers and sql.Null wrappers.
func nullBase(t reflect.Type) reflect.Type {
	for {
		switch {
		case t.Kind() == reflect.Pointer:
			t = t.Elem()
		case isNullWrapper(t):
			t = t.Field(0).Type
		default:
			return t
		}
	}
}

// assign sets dst, a field with a codec, to v, converting between a type, a
// pointer to it, its sql.Null wrapper and a named type of the same family. null
// reports that v is NULL, which leaves dst as it is.
func assign(dst reflect.Value, v any) (null bool, err error) {
	src := reflect.ValueOf(v)
	for src.IsValid() {
		if src.Type() == dst.Type() {
			dst.Set(src)
			return src.Kind() == reflect.Pointer && src.IsNil(), nil
		}
		switch {
		case src.Kind() == reflect.Pointer:
			if src.IsNil() {
				return true, nil
			}
			src = src.Elem()
			continue
		case isNullWrapper(src.Type()):
			if !src.Field(1).Bool() {
				return true, nil
			}
			src = src.Field(0)
			continue
		}
		return false, convertInto(dst, src)
	}
	return true, nil
}

// convertInto sets dst to src, whose type is neither a pointer nor a sql.Null.
func convertInto(dst, src reflect.Value) error {
	field := dst.Type()
	for {
		switch {
		case dst.Kind() == reflect.Pointer:
			dst.Set(reflect.New(dst.Type().Elem()))
			dst = dst.Elem()
			continue
		case isNullWrapper(dst.Type()):
			dst.Field(1).SetBool(true)
			dst = dst.Field(0)
			continue
		}
		break
	}
	st, dt := src.Type(), dst.Type()
	switch {
	case st.AssignableTo(dt):
		dst.Set(src)
		return nil
	case converts(st, dt):
		c := src.Convert(dt)
		if isIntKind(dt.Kind()) && !sameInteger(src, c) {
			return errors.New("the value overflows a field of type " + field.String())
		}
		dst.Set(c)
		return nil
	}
	return fmt.Errorf("a %s is not a value of the field, a %s", st, field)
}

// converts reports whether convertInto takes a value of type src for one of type dst,
// neither a pointer nor a sql.Null: the same type, or another of its kind or family.
func converts(src, dst reflect.Type) bool {
	return src.AssignableTo(dst) || src.ConvertibleTo(dst) &&
		(src.Kind() == dst.Kind() || familyOf(src) != familyOther && familyOf(src) == familyOf(dst))
}

// sameInteger reports whether a and b hold one integer.
func sameInteger(a, b reflect.Value) bool {
	switch {
	case a.CanInt() && b.CanInt():
		return a.Int() == b.Int()
	case a.CanUint() && b.CanUint():
		return a.Uint() == b.Uint()
	case a.CanInt() && b.CanUint():
		return a.Int() >= 0 && uint64(a.Int()) == b.Uint()
	case a.CanUint() && b.CanInt():
		return b.Int() >= 0 && uint64(b.Int()) == a.Uint()
	}
	return true
}
