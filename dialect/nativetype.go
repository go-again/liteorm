package dialect

import "reflect"

// NativeTypeMapper is an optional capability for a dialect whose driver binds and
// scans a standard-library struct type that implements neither sql.Scanner nor
// driver.Valuer, storing it in a column type of its own (Postgres, whose driver
// stores a netip.Addr as inet). On a dialect without it such a field needs a
// codec, and a model that has one without is an error.
//
// liteorm asks about the types of model fields that hold a netip.Addr, a
// netip.Prefix or a net.IPNet, themselves or through any number of pointers,
// slices and arrays, and about slices, other than one of bytes, and arrays of any
// type, for a dialect with [FeatArray]. Every other type is stored, or refused, by
// the same rules on every dialect, and is never asked about.
//
// The zero netip.Addr and netip.Prefix are not valid addresses and stand for
// NULL: the driver of a dialect that maps them binds one as NULL and scans NULL
// into one.
type NativeTypeMapper interface {
	// NativeColumnType returns the column type auto-migrate gives a field of type
	// t without a type: tag, and whether the driver stores t as it is.
	NativeColumnType(t reflect.Type) (columnType string, ok bool)
}
