package scan

import (
	"reflect"
	"strings"

	"liteorm.org/codec"
)

// StorageType reports how column col of T is stored. goType is the Go type of
// the value bound into the column: the field's own type, or, for a field with a
// codec, the type the codec's storage kind holds (string for Text, []byte for
// Blob, int64 for Integer). sqlType is the column type the field's orm or gorm
// tag declares with `type:`, as written, or "" when it declares none. ok is
// false when T has no column col.
func StorageType[T any](col string) (goType reflect.Type, sqlType string, ok bool) {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok {
		return nil, "", false
	}
	f := p.fields[i]
	sf := p.typ.FieldByIndex(f.index)
	goType = sf.Type
	if f.codec != nil {
		goType = storageGoType(codec.StorageKindOf(f.codec))
	}
	return goType, declaredType(sf), true
}

// storageGoType maps a codec storage kind to the Go type of its stored values.
func storageGoType(k codec.StorageKind) reflect.Type {
	switch k {
	case codec.Blob:
		return reflect.TypeFor[[]byte]()
	case codec.Integer:
		return reflect.TypeFor[int64]()
	default:
		return reflect.TypeFor[string]()
	}
}

// declaredType returns the `type:` option of sf's orm tag, or, when it has no
// orm tag, of its gorm tag; "" when neither declares one.
func declaredType(sf reflect.StructField) string {
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		_, opts := ParseList(tag)
		for _, o := range opts {
			if k, v, _ := strings.Cut(o, ":"); OptionKey(k) == OptType {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		return ParseGormTag(tag)[OptType]
	}
	return ""
}
