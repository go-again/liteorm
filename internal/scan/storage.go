package scan

import (
	"reflect"

	"liteorm.org/codec"
)

// StorageType reports how column col of T is stored. goType is the Go type of
// the value bound into the column: the field's own type, or, for a field with a
// codec, the type the codec's storage kind holds (string for StoreText, []byte
// for StoreBlob, int64 for StoreInteger). sqlType is the column type the field's orm or gorm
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
	case codec.StoreBlob:
		return reflect.TypeFor[[]byte]()
	case codec.StoreInteger:
		return reflect.TypeFor[int64]()
	default:
		return reflect.TypeFor[string]()
	}
}

// declaredType returns the `type:` option of sf's orm tag, or, when it has no
// orm tag, of its gorm tag; "" when neither declares one.
func declaredType(sf reflect.StructField) string {
	kind, tag := LookupTag(sf)
	switch kind {
	case TagORM:
		_, rest := ParseList(tag)
		return lastOptions(kind, rest).value(OptType)
	case TagGorm:
		return gormOptions(tag).value(OptType)
	}
	return ""
}

// HoldsNull reports whether column col of T can be NULL in a row a read of T
// accepts. It is false for a primary key and for a field whose Go type has no
// NULL (a string, a number, a time.Time), since scanning NULL into one fails. It
// is true for everything else: a pointer, a sql.Null* or other sql.Scanner, a
// []byte, a bool or a field with a codec (which read NULL as their zero value), a
// field reads don't fill, and a column T does not have.
func HoldsNull[T any](col string) bool { return HoldsNullOf(reflect.TypeFor[T](), col) }

// HoldsNullOf is HoldsNull for a model type known only at runtime.
func HoldsNullOf(t reflect.Type, col string) bool {
	p := planForType(t)
	i, ok := p.byDB[col]
	if !ok {
		return true
	}
	f := p.fields[i]
	if f.pk {
		return false
	}
	if f.codec != nil || !f.access.Read {
		return true
	}
	switch f.kind {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Bool:
		return true
	}
	return reflect.PointerTo(p.typ.FieldByIndex(f.index).Type).Implements(scannerType)
}
