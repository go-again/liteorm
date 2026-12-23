package sqlgen

import (
	"net"
	"net/netip"
	"reflect"
)

// postgresNativeTypes maps each struct type pgx binds and scans by itself to the
// Postgres type pgx takes it for. A netip.Prefix may have host bits set, which a
// CIDR column refuses and an INET one, declared with type:, takes.
var postgresNativeTypes = map[reflect.Type]string{
	reflect.TypeFor[netip.Addr]():   "INET",
	reflect.TypeFor[netip.Prefix](): "CIDR",
	reflect.TypeFor[net.IPNet]():    "CIDR",
}

// NativeColumnType maps a pointer to a native type like the type itself, and a
// slice or an array of one, however deep, to an array of its column type.
func (postgresDialect) NativeColumnType(t reflect.Type) (string, bool) {
	array := ""
	for {
		switch t.Kind() {
		case reflect.Slice, reflect.Array:
			array = "[]"
		case reflect.Pointer:
		default:
			c, ok := postgresNativeTypes[t]
			if !ok {
				return "", false
			}
			return c + array, true
		}
		t = t.Elem()
	}
}
