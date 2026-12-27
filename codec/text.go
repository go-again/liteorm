package codec

import (
	"encoding"
	"fmt"
	"reflect"
	"strconv"
)

// textCodec stores a field as the text its type makes of itself: what MarshalText returns
// is written and UnmarshalText reads it, an empty text included, which is what the zero
// value of a type such as netip.Addr makes. A nil pointer is NULL, and so is a nil slice or
// map, such as a net.IP, where the column can hold one.
type textCodec struct{}

var (
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// CheckType returns an error for a field type that has no text form both ways. The methods
// may be those of the type itself or of a pointer to it.
func (textCodec) CheckType(t reflect.Type) error {
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	p := reflect.PointerTo(base)
	missing := ""
	switch {
	case base.Kind() == reflect.Interface:
		return fmt.Errorf("codec: text can't read a value back into a %s: use a type of its own with the methods MarshalText and UnmarshalText", t)
	case !p.Implements(textMarshaler):
		missing = "MarshalText"
	case !p.Implements(textUnmarshaler):
		missing = "UnmarshalText"
	default:
		return nil
	}
	return fmt.Errorf("codec: text needs a type with the methods MarshalText and UnmarshalText, and %s has no %s", t, missing)
}

func (c textCodec) Encode(v any) (any, error) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return nil, nil
	}
	if err := c.CheckType(rv.Type()); err != nil {
		return nil, err
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}
	if !rv.CanAddr() { // for a MarshalText of the pointer
		p := reflect.New(rv.Type())
		p.Elem().Set(rv)
		rv = p.Elem()
	}
	b, err := rv.Addr().Interface().(encoding.TextMarshaler).MarshalText()
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (c textCodec) Decode(src any, dst any) error {
	if n, ok := src.(int64); ok { // a number, in a column that isn't one of text
		src = strconv.FormatInt(n, 10)
	}
	b, err := coerce[[]byte](src)
	if err != nil || src == nil {
		return err
	}
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("codec: text dst is %T, want a pointer to the field", dst)
	}
	rv = rv.Elem()
	if err := c.CheckType(rv.Type()); err != nil {
		return err
	}
	field, value := rv, reflect.New(rv.Type()).Elem()
	for rv = value; rv.Kind() == reflect.Pointer; rv = rv.Elem() {
		rv.Set(reflect.New(rv.Type().Elem()))
	}
	if err := rv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText(b); err != nil {
		return err
	}
	field.Set(value)
	return nil
}

func (textCodec) StorageKind() StorageKind { return StorageText }

// Deterministic is true: a type has one text form for a value.
func (textCodec) Deterministic() bool { return true }

// EncodesNothing reports whether v is a nil slice or map, which a nullable column stores as
// NULL.
func (textCodec) EncodesNothing(v, _ any) bool {
	rv := reflect.ValueOf(v)
	return (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map) && rv.IsNil()
}
