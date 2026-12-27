package scan

import (
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// addrDialect stores a netip.Addr itself, and nothing else.
type addrDialect struct{ dialect.Dialect }

func (addrDialect) NativeColumnType(t reflect.Type) (string, bool) {
	return "ADDRESS", derefType(t) == reflect.TypeFor[netip.Addr]()
}

type nativeAddr struct {
	ID   int64
	Host netip.Addr
	Next *netip.Addr `orm:"next,notnull"`
}

type nativeNets struct {
	ID     int64
	Prefix netip.Prefix
	Net    net.IPNet
	Hosts  []netip.Addr
}

type nativeEmbed struct {
	netip.Prefix
	ID int64
}

// TestNativeTypeFields: a field of a type some driver stores by itself is a column
// with or without a tag, stored where the dialect maps the type and refused
// elsewhere with an error pointing at a codec.
func TestNativeTypeFields(t *testing.T) {
	if got, want := planColumns(reflect.TypeFor[nativeAddr]()), []string{"id", "host", "next"}; !slices.Equal(got, want) {
		t.Errorf("columns = %v, want %v", got, want)
	}
	if got, want := planColumns(reflect.TypeFor[nativeEmbed]()), []string{"prefix", "id"}; !slices.Equal(got, want) {
		t.Errorf("columns of an embed = %v, want %v", got, want)
	}
	native := addrDialect{sqlgen.SQLite}
	if err := ModelError[nativeAddr](native); err != nil {
		t.Errorf("on a dialect with the type: %v", err)
	}
	refused := func(name, field string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "field "+field+":") || !strings.Contains(err.Error(), "codec:json") {
			t.Errorf("%s: %v; want an error naming field %s and codec:json", name, err, field)
		}
	}
	refused("SQLite", "Host", ModelError[nativeAddr](sqlgen.SQLite))
	refused("nil dialect", "Host", ModelError[nativeAddr](nil))
	refused("a type the dialect does not map", "Prefix", ModelError[nativeNets](native))
	for _, m := range []error{ModelError[nativeAddr](sqlgen.Postgres), ModelError[nativeNets](sqlgen.Postgres), ModelError[nativeEmbed](sqlgen.Postgres)} {
		if m != nil {
			t.Errorf("Postgres: %v", m)
		}
	}
}

// TestNativeTypeNulls: the zero netip.Addr and netip.Prefix are NULL, and a
// net.IPNet holds none.
func TestNativeTypeNulls(t *testing.T) {
	type model struct {
		Host   netip.Addr
		Prefix netip.Prefix
		Net    net.IPNet
		NetPtr *net.IPNet
	}
	for col, want := range map[string]bool{"host": true, "prefix": true, "net": false, "net_ptr": true} {
		if HoldsNull[model](col) != want || takesNull[model](col) != want {
			t.Errorf("%s: HoldsNull = %v, TakesNull = %v, want %v", col, HoldsNull[model](col), takesNull[model](col), want)
		}
	}
	for typ, want := range map[reflect.Type]bool{reflect.TypeFor[netip.Addr](): true, reflect.TypeFor[*net.IPNet](): true, reflect.TypeFor[wallClock](): false} {
		if got := OneColumn(typ); got != want {
			t.Errorf("OneColumn(%v) = %v, want %v", typ, got, want)
		}
	}
}

// TestPostgresMapsEveryNativeType: the Postgres dialect has a column type for
// every type valueStructs makes a column, through pointers, slices and arrays, and
// is not asked about any other.
func TestPostgresMapsEveryNativeType(t *testing.T) {
	for typ := range valueStructs {
		base, ok := NativeColumnType(sqlgen.Postgres, typ)
		if !ok || base == "" {
			t.Errorf("%v: no column type", typ)
		}
		for _, c := range []struct {
			typ  reflect.Type
			want string
		}{
			{reflect.PointerTo(typ), base},
			{reflect.SliceOf(typ), base + "[]"},
			{reflect.PointerTo(reflect.ArrayOf(2, reflect.PointerTo(typ))), base + "[]"},
		} {
			if got, ok := NativeColumnType(sqlgen.Postgres, c.typ); !ok || got != c.want {
				t.Errorf("%v: %q, %v; want %q", c.typ, got, ok, c.want)
			}
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[net.IP](), reflect.TypeFor[[4]byte](), reflect.TypeFor[[]map[string]int](), reflect.TypeFor[wallClock](), reflect.TypeFor[map[string]netip.Addr]()} {
		if got, ok := NativeColumnType(sqlgen.Postgres, typ); ok {
			t.Errorf("%v: %q, want none", typ, got)
		}
	}
}
