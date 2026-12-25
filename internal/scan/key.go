package scan

import (
	"fmt"
	"reflect"

	"liteorm.org/codec"
	"liteorm.org/dialect"
)

// A key is compared with a column as the column stores it. These functions give a key's
// value that form: through the codec of the column's field, converted to the field's type
// first, and marked for the column type and the zone the field declares. A codec that
// doesn't say it is deterministic is an error, since the value it gives now is not the one
// that is stored.

// KeyRow returns the values keys of T's columns cols, one each, as the columns store them.
func KeyRow[T any](d dialect.Dialect, cols []string, keys []any) ([]any, error) {
	return KeyRowOf(d, reflect.TypeFor[T](), cols, keys)
}

// KeyRowOf is KeyRow for a model type known only at runtime.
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
