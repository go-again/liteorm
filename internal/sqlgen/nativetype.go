package sqlgen

import (
	"database/sql"
	"database/sql/driver"
	"net"
	"net/netip"
	"reflect"
	"time"

	"liteorm.org/internal/goclass"
)

// postgresNativeTypes maps each struct type pgx binds and scans by itself to the
// Postgres type pgx takes it for. A netip.Prefix may have host bits set, which a
// CIDR column refuses and an INET one, declared with type:, takes.
var postgresNativeTypes = map[reflect.Type]string{
	reflect.TypeFor[netip.Addr]():   "INET",
	reflect.TypeFor[netip.Prefix](): "CIDR",
	reflect.TypeFor[net.IPNet]():    "CIDR",
}

// NativeColumnType maps a pointer to a type like the type itself, and a slice or an array,
// however deep, to an array of the column type of its elements. 16 bytes, uuid.UUID among
// them, are a UUID. pgx has no column for an array of another number of bytes, and one of a
// type that converts itself could hold anything.
func (postgresDialect) NativeColumnType(t reflect.Type) (string, bool) {
	array := ""
	for {
		if c, ok := postgresNativeTypes[t]; ok {
			return c + array, true
		}
		k := t.Kind()
		bytes := (k == reflect.Slice || k == reflect.Array) && t.Elem().Kind() == reflect.Uint8
		switch {
		case k == reflect.Array && bytes && t.Len() == 16:
			return "UUID" + array, true
		case k == reflect.Array && bytes, t.Implements(valuerType), reflect.PointerTo(t).Implements(scannerType):
			return "", false
		case t == timeType:
			return postgresTypes.classes[goclass.Time] + array, array != ""
		case bytes:
			return postgresTypes.classes[goclass.Bytes] + array, array != ""
		case k == reflect.Slice, k == reflect.Array:
			array = "[]"
		case k == reflect.Pointer:
		default:
			c := goclass.Of(k.String())
			return postgresTypes.classes[c] + array, array != "" && (c != goclass.Text || k == reflect.String)
		}
		t = t.Elem()
	}
}

var (
	timeType    = reflect.TypeFor[time.Time]()
	valuerType  = reflect.TypeFor[driver.Valuer]()
	scannerType = reflect.TypeFor[sql.Scanner]()
)
