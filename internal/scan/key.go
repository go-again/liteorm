package scan

import (
	"bytes"
	"database/sql/driver"
	"fmt"
	"reflect"
	"time"

	"liteorm.org/codec"
	"liteorm.org/dialect"
)

// A key is compared with a column as the column stores it. These functions give a key's
// value that form: through the codec of the column's field, converted to the field's type
// first, and marked for the column type and the zone the field declares. A codec that
// doesn't say it is deterministic is an error, since the value it gives now is not the one
// that is stored.

// KeyRowOf returns the values keys of the columns cols of the model t, one each, as the
// columns store them.
func KeyRowOf(d dialect.Dialect, t reflect.Type, cols []string, keys []any) ([]any, error) {
	p := planForType(t)
	out := make([]any, len(keys))
	for i, k := range keys {
		v, err := p.encodeKey(cols[i], k)
		if err != nil {
			return nil, err
		}
		out[i] = p.markArg(d, cols[i], v)
	}
	return out, nil
}

// KeysOf returns keys, each a value of the column col of the struct type t, as the column
// stores them. It returns keys itself when that changes nothing, and never modifies it.
func KeysOf(d dialect.Dialect, t reflect.Type, col string, keys []any) ([]any, error) {
	p := planForType(t)
	if i, ok := p.byDB[col]; !ok || p.fields[i].codec == nil {
		return MarkArgsOf(d, t, col, keys), nil
	}
	out := make([]any, len(keys))
	for i, k := range keys {
		v, err := p.encodeKey(col, k)
		if err != nil {
			return nil, err
		}
		out[i] = p.markArg(d, col, v)
	}
	return out, nil
}

// KeptKeyOf returns the value of the key column col of row as the column stores it, to be
// kept while other code may change row: it shares no memory with it.
func KeptKeyOf(d dialect.Dialect, row reflect.Value, col string) (any, error) {
	p := planForType(row.Type())
	v, err := p.encodeKey(col, ValuesOf(row, []string{col})[0])
	if err != nil {
		return nil, err
	}
	if v, err = detach(v); err != nil {
		return nil, err
	}
	return p.markArg(d, col, v), nil
}

// detach returns v, an argument, without the memory it shares with the value it was read
// from. A driver.Valuer that holds references becomes its driver value, since only its own
// code knows what to copy.
func detach(v any) (any, error) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || !refers(rv.Type()) || rv.Kind() == reflect.Pointer && rv.IsNil() {
		return v, nil // the interface holds a copy already
	}
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		return reflect.AppendSlice(reflect.MakeSlice(rv.Type(), 0, rv.Len()), rv).Interface(), nil
	}
	pointer := rv.Kind() == reflect.Pointer
	if vr, ok := v.(driver.Valuer); ok && !(pointer && !refers(rv.Type().Elem())) {
		dv, err := vr.Value()
		if b, ok := dv.([]byte); ok {
			dv = bytes.Clone(b)
		}
		return dv, err
	}
	if !pointer {
		return v, nil
	}
	elem, err := detach(rv.Elem().Interface())
	if err != nil {
		return nil, err
	}
	// It stays a pointer, whose type may be the one that has the Value method.
	c := reflect.New(rv.Type().Elem())
	c.Elem().Set(reflect.ValueOf(elem))
	return c.Interface(), nil
}

// refers reports whether a copy of a value of type t can share memory with it that code
// may change.
func refers(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Array:
		return refers(t.Elem())
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return false
		}
		for i := range t.NumField() {
			if refers(t.Field(i).Type) {
				return true
			}
		}
		return false
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return true
	}
	return false
}

// EncodeKeyOf returns v, a value of the column col of the struct type t, as the field's
// codec stores it, and v itself when the field has none. It isn't marked.
func EncodeKeyOf(t reflect.Type, col string, v any) (any, error) {
	return planForType(t).encodeKey(col, v)
}

// encodeKey is EncodeKeyOf for the type of p.
func (p *plan) encodeKey(col string, v any) (any, error) {
	i, ok := p.byDB[col]
	if !ok || p.fields[i].codec == nil {
		return v, nil
	}
	f := &p.fields[i]
	v, err := f.encode(v)
	if err == nil && !codec.IsDeterministic(f.codec) {
		return nil, fmt.Errorf("liteorm: column %q of %s is a key stored through a codec that doesn't say it is deterministic, so no row can be found by it (see codec.Deterministic)", col, p.typ)
	}
	return v, err
}

// KeyDest returns the scan target for a value of the column col of the struct type t: dst,
// a settable value of the field's type, through the field's codec if it has one.
func KeyDest(t reflect.Type, col string, dst reflect.Value) any {
	p := planForType(t)
	if i, ok := p.byDB[col]; ok && p.fields[i].codec != nil {
		return codecScanner{p: p, f: &p.fields[i], dst: dst, nulls: nullKeeps}
	}
	return dst.Addr().Interface()
}
