package scan

import (
	"errors"
	"fmt"
	"reflect"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// declaredTypes caches, per model type, the column types its fields declare with
// `type:`, by column name; nil for a model that declares none. Read-only.
var declaredTypes GenCache[reflect.Type, map[string]string]

// declared returns the column types p's fields declare, by column name.
func (p *plan) declared() map[string]string {
	return declaredTypes.Get(p.typ, func() map[string]string {
		var m map[string]string
		for i := range p.fields {
			f := &p.fields[i]
			if t := declaredType(p.typ.FieldByIndex(f.index)); t != "" {
				if m == nil {
					m = map[string]string{}
				}
				m[f.db] = t
			}
		}
		return m
	})
}

// argKind returns the kind d gives the values of column col, by the column type
// its field declares.
func (p *plan) argKind(d dialect.Dialect, col string) typedarg.Kind {
	if t, ok := d.(typedarg.Typer); ok {
		if sqlType := p.declared()[col]; sqlType != "" {
			return t.ArgKind(sqlType)
		}
	}
	return typedarg.None
}

// mark marks each of vals, the values of the columns cols, in place.
func (p *plan) mark(d dialect.Dialect, cols []string, vals []any) {
	if _, ok := d.(typedarg.Typer); !ok || len(p.declared()) == 0 {
		return
	}
	for i, c := range cols {
		vals[i] = typedarg.Mark(p.argKind(d, c), vals[i])
	}
}

// ArgKind returns the kind d gives the values of T's column col, by the column
// type its field declares with `type:`; typedarg.None when it declares none or T
// has no such column.
func ArgKind[T any](d dialect.Dialect, col string) typedarg.Kind { return planFor[T]().argKind(d, col) }

// MarkArg returns v, a value compared with or stored in T's column col, marked
// for the column type its field declares. It applies no codec.
func MarkArg[T any](d dialect.Dialect, col string, v any) any {
	return typedarg.Mark(planFor[T]().argKind(d, col), v)
}

// MarkArgs is MarkArg for one value per column of cols; it returns a new slice.
func MarkArgs[T any](d dialect.Dialect, cols []string, vals []any) []any {
	out := make([]any, len(vals))
	copy(out, vals)
	planFor[T]().mark(d, cols[:len(vals)], out)
	return out
}

// MarkArgsOf returns vals, each a value compared with or stored in column col of
// the struct type t, marked for the column type its field declares. It returns vals
// itself when there is nothing to mark, and never modifies it.
func MarkArgsOf(d dialect.Dialect, t reflect.Type, col string, vals []any) []any {
	k := planForType(t).argKind(d, col)
	if k == typedarg.None {
		return vals
	}
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = typedarg.Mark(k, v)
	}
	return out
}

// EncodeArg returns v as an insert would bind it into T's column col: encoded by
// the field's codec, if it has one, and marked for the column type the field
// declares. For a codec v is first converted to the field's own type, through
// pointers and sql.Null wrappers; a value the field could not hold is an error.
// A nil pointer or an invalid sql.Null is NULL. The value of a column T does not
// have is returned as it is.
func EncodeArg[T any](d dialect.Dialect, col string, v any) (any, error) {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok {
		return v, nil
	}
	if f := &p.fields[i]; f.codec != nil {
		fv := reflect.New(p.typ.FieldByIndex(f.index).Type).Elem()
		null, err := assign(fv, v)
		if err != nil {
			return nil, fmt.Errorf("liteorm: encode column %q: %w", col, err)
		}
		if null {
			return nil, nil
		}
		if v, err = f.codec.Encode(fv.Interface()); err != nil {
			return nil, fmt.Errorf("liteorm: encode column %q: %w", col, err)
		}
	}
	return typedarg.Mark(p.argKind(d, col), v), nil
}

// CodecStorage returns the storage kind of the codec of T's column col; ok is
// false when the column has no codec.
func CodecStorage[T any](col string) (kind codec.StorageKind, ok bool) {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok || p.fields[i].codec == nil {
		return codec.StoreText, false
	}
	return codec.StorageKindOf(p.fields[i].codec), true
}

// FieldType returns the Go type of the field of T's column col; ok is false when
// T has no such column.
func FieldType[T any](col string) (t reflect.Type, ok bool) {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok {
		return nil, false
	}
	return p.typ.FieldByIndex(p.fields[i].index).Type, true
}

// TakesNull reports whether the field of T's column col has a Go value for NULL,
// so that a write of T could store one and a read gives it back: a pointer, a
// slice, a map, an interface or a type that scans itself (the sql.Null types).
// It is false for a primary key, and true for a column T does not have.
func TakesNull[T any](col string) bool {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok {
		return true
	}
	f := &p.fields[i]
	if f.pk {
		return false
	}
	t := p.typ.FieldByIndex(f.index).Type
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	}
	return reflect.PointerTo(t).Implements(scannerType)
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
	case st.ConvertibleTo(dt) && (st.Kind() == dt.Kind() || familyOf(st) != familyOther && familyOf(st) == familyOf(dt)):
		c := src.Convert(dt)
		if isIntKind(dt.Kind()) && !sameInteger(src, c) {
			return errors.New("the value overflows a field of type " + field.String())
		}
		dst.Set(c)
		return nil
	}
	return fmt.Errorf("a %s is not a value of the field, a %s", st, field)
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
