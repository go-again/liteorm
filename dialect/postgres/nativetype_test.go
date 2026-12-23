package postgres

import (
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestNativeColumnTypesArePgxTypes: the column type the dialect gives a Go type is
// the one pgx binds the type as, and the zero of a type that stands for NULL is
// bound as NULL.
func TestNativeColumnTypesArePgxTypes(t *testing.T) {
	m := sqlgen.Postgres.(dialect.NativeTypeMapper)
	types := goTypes()
	for _, v := range []any{netip.Addr{}, netip.Prefix{}, net.IPNet{}} {
		typ := reflect.TypeOf(v)
		column, ok := m.NativeColumnType(typ)
		pg, known := types.TypeForValue(v)
		if !ok || !known || strings.ToLower(column) != pg.Name {
			t.Errorf("%v: column type %q, %v; pgx binds it as %+v", typ, column, ok, pg)
			continue
		}
		if typ == reflect.TypeFor[net.IPNet]() {
			continue // its zero value is no NULL, and pgx refuses it
		}
		buf, err := types.Encode(pg.OID, types.FormatCodeForOID(pg.OID), v, nil)
		if err != nil || buf != nil {
			t.Errorf("the zero %v is bound as %v, %v; want NULL", typ, buf, err)
		}
		if err := types.Scan(pg.OID, types.FormatCodeForOID(pg.OID), nil, reflect.New(typ).Interface()); err != nil {
			t.Errorf("NULL into a %v: %v", typ, err)
		}
	}
}
