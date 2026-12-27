package scan

import (
	"reflect"
	"strings"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// StorageTypeOf reports how the column col of the model t is stored on d. goType is the
// canonical Go type name of what the column holds (see ColumnGoType), or, for a field with
// a codec, of what the codec's storage kind holds. sqlType is the column type the field
// declares, by its tag or by its type (see dialect.ColumnTyper), as written, or "" when it
// declares none. ok is false when t has no column col.
func StorageTypeOf(d dialect.Dialect, t reflect.Type, col string) (goType, sqlType string, ok bool) {
	p := planForType(t)
	i, ok := p.byDB[col]
	if !ok {
		return "", "", false
	}
	f := &p.fields[i]
	return f.columnGoType(), f.declaredType(d), true
}

// storageGoType maps a codec storage kind to the Go type of its stored values.
func storageGoType(k codec.StorageKind) reflect.Type {
	switch k {
	case codec.StorageBlob:
		return reflect.TypeFor[[]byte]()
	case codec.StorageInteger:
		return reflect.TypeFor[int64]()
	default:
		return reflect.TypeFor[string]()
	}
}

// GenericTypeName reports whether declared, the value of a `type:` option, names
// the kind of value the column holds instead of a SQL type: bytes, string or uint,
// in any letter case, which no server has as a type. goType is then the canonical Go
// type name that decides the column type: an integer field keeps its own, so its
// width, and field is the canonical name of its type.
func GenericTypeName(declared, field string) (goType string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(declared)) {
	case "bytes":
		return "[]byte", true
	case "string":
		return "string", true
	case "uint":
		if goclass.Of(field).Integer() {
			return field, true
		}
		return "uint64", true
	}
	return "", false
}

// declaredType returns the SQL type of sf's `type:` option, in its orm tag or, when
// it has no orm tag, its gorm tag; "" when it declares none or a generic type (see
// GenericTypeName).
func declaredType(sf reflect.StructField) string {
	t := typeOption(sf)
	if _, ok := GenericTypeName(t, ""); ok {
		return ""
	}
	return t
}

// typeOption returns the `type:` option of sf's orm tag, or, when it has no orm
// tag, of its gorm tag; "" when neither has one.
func typeOption(sf reflect.StructField) string { return schemaOptions(sf).value(OptType) }

// IsNullDefault reports whether def, the value of a default: option, is NULL.
func IsNullDefault(def string) bool { return strings.EqualFold(strings.Trim(def, "() "), "null") }

// schemaOptions returns the options of sf's orm tag, or, when it has no orm tag, of its
// gorm tag: those that describe the column itself.
func schemaOptions(sf reflect.StructField) tagOptions {
	kind, tag := LookupTag(sf)
	switch kind {
	case TagORM:
		_, rest := ParseList(tag)
		return lastOptions(kind, rest)
	case TagGorm:
		return gormOptions(tag)
	}
	return tagOptions{}
}

// HoldsNullOf reports whether the column col of the table of the model t can be NULL in a
// row a read of it accepts. It is false for a column that t makes NOT NULL, and otherwise
// as ReadsNullOf says.
func HoldsNullOf(t reflect.Type, col string) bool {
	p := planForType(t)
	i, ok := p.byDB[col]
	return !ok || !p.fields[i].notNull && ReadsNullOf(t, col)
}

// ReadsNullOf reports whether a read into t accepts a NULL in the column col, wherever the
// row comes from. It is false for a primary key and for a field that can't read NULL (see
// readsNull), since a read of one fails, and true for any other field, one reads don't
// fill included, and for a column t does not have.
func ReadsNullOf(t reflect.Type, col string) bool {
	p := planForType(t)
	i, ok := p.byDB[col]
	if !ok {
		return true
	}
	f := &p.fields[i]
	return !f.pk && (!f.access.Read || f.readsNull())
}

// readsNull reports whether NULL can be read into the field f: a pointer, a
// slice, a map, an interface, a type that scans itself (the sql.Null types), a
// netip.Addr or a netip.Prefix. A slice of bytes of any type, []byte, net.IP,
// net.HardwareAddr, json.RawMessage or a program's own, reads NULL as the nil
// slice on every backend; another slice or a map reads it on the backends that
// store the type. A codec decides instead of the type of its field when it is a
// codec.NullDecoder, and stands between the field and the driver otherwise, so
// that of the types that scan themselves only the sql.Null ones, whose zero
// value is NULL, read it.
func (f *field) readsNull() bool {
	t := f.typ
	if zeroIsNull(t) {
		return true
	}
	if f.codec != nil {
		_, ok := nullDecoder(f.codec)
		return ok
	}
	return valueStructs[t].zeroIsNull || reflect.PointerTo(t).Implements(scannerType)
}

// zeroIsNull reports whether the zero value of t stands for NULL whoever scans
// it: a nil pointer, slice, map or interface, or an invalid sql.Null.
func zeroIsNull(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	}
	return isNullWrapper(t)
}
