package conformance_test

import (
	"context"
	"net"
	"net/netip"
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// netHost has a field of each network type a driver may store by itself, keyed by
// one of them.
type netHost struct {
	Addr    netip.Addr    `orm:"addr,pk"`
	Subnet  netip.Prefix  `orm:",index"`
	Net     net.IPNet     `orm:",notnull"`
	Gateway *netip.Addr   // nil and the zero Addr are both NULL
	Route   *net.IPNet    `orm:"route"`
	Peers   []netip.Addr  `orm:"peers"`
	Any     netip.Prefix  `orm:"any_prefix,type:inet"`
	Plain   net.IP        `orm:"plain,type:inet"`
	Labels  []sharedLabel `orm:"m2m:net_host_labels"`
}

type sharedLabel struct {
	ID   int64
	Name string
}

type netAddrField struct {
	ID   int64
	Host netip.Addr
}

type netPrefixField struct {
	ID     int64
	Subnet *netip.Prefix `orm:",notnull"`
}

type netIPNetField struct {
	ID  int64
	Net net.IPNet
}

type netSliceField struct {
	ID    int64
	Peers []netip.Addr
}

// netEncoded stores the same types through a codec.
type netEncoded struct {
	ID     int64
	Host   netip.Addr   `orm:"host,codec:json"`
	Subnet netip.Prefix `orm:"subnet,codec:json"`
	Net    *net.IPNet   `orm:"net,codec:json"`
}

func ipNet(t *testing.T, s string) net.IPNet {
	t.Helper()
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	return *n
}

// TestNativeNetworkTypesAllBackends: a field of a network type of the standard
// library is a column wherever the driver stores the type: migrated, written singly
// and in bulk, read, filtered, updated and loaded through both front-ends. Elsewhere
// the model is refused before any SQL.
func TestNativeNetworkTypesAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			if _, ok := db.Dialect().(dialect.NativeTypeMapper); !ok {
				checkUnstorable(ctx, t, db, o, netAddrField{}, "Host")
				checkUnstorable(ctx, t, db, o, netPrefixField{}, "Subnet")
				checkUnstorable(ctx, t, db, o, netIPNetField{}, "Net")
				checkUnstorable(ctx, t, db, o, netSliceField{}, "Peers")
				return
			}
			tables := []string{"net_host_labels", "net_host", "shared_label"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{sharedLabel{}, netHost{}}); err != nil {
				t.Fatalf("AutoMigrate: %v", err)
			}
			cols, err := orm.IntrospectColumnTypes(ctx, db, "net_host")
			if err != nil {
				t.Fatal(err)
			}
			types := map[string]string{}
			for _, c := range cols {
				types[c.Name] = c.Type
			}
			for col, want := range map[string]string{"addr": "inet", "subnet": "cidr", "net": "cidr", "gateway": "inet", "route": "cidr", "peers": "ARRAY", "any_prefix": "inet", "plain": "inet"} {
				if types[col] != want {
					t.Errorf("column %s is %s, want %s", col, types[col], want)
				}
			}

			gateway, route := netip.MustParseAddr("10.0.0.1"), ipNet(t, "192.168.0.0/16")
			full := netHost{
				Addr: netip.MustParseAddr("10.0.0.7"), Subnet: netip.MustParsePrefix("10.0.0.0/24"), Net: ipNet(t, "2001:db8::/32"),
				Gateway: &gateway, Route: &route, Peers: []netip.Addr{gateway, netip.MustParseAddr("::1")},
				Any: netip.MustParsePrefix("10.0.0.7/24"), Plain: net.IPv4(10, 0, 0, 9),
			}
			bare := netHost{Addr: netip.MustParseAddr("2001:db8::1"), Net: ipNet(t, "10.0.0.0/8")}
			hosts, builder := orm.NewRepo[netHost](db), query.NewRepo[netHost](db)
			if err := hosts.Create(ctx, &full); err != nil {
				t.Fatalf("orm Create: %v", err)
			}
			if err := builder.InsertMany(ctx, []netHost{bare}); err != nil {
				t.Fatalf("query InsertMany: %v", err)
			}
			same := func(name string, got netHost, err error, want netHost) {
				t.Helper()
				if !got.Plain.Equal(want.Plain) {
					t.Errorf("%s: Plain = %v, want %v", name, got.Plain, want.Plain)
				}
				got.Plain, want.Plain, got.Labels = nil, nil, nil // 4 and 16 byte forms of one address
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %+v, %v; want %+v", name, got, err, want)
				}
			}
			for _, want := range []netHost{full, bare} {
				got, err := hosts.Get(ctx, want.Addr)
				same("orm Get", got, err, want)
			}
			for name, p := range map[string]query.Predicate{
				"Eq on an Addr":     query.Col[netip.Addr]("addr").Eq(full.Addr),
				"In on an Addr":     query.Col[netip.Addr]("addr").In(full.Addr, gateway),
				"Eq on a Prefix":    query.Col[netip.Prefix]("subnet").Eq(full.Subnet),
				"Eq on an IPNet":    query.Col[net.IPNet]("net").Eq(full.Net),
				"Eq on a pointer":   query.Col[netip.Addr]("gateway").Eq(gateway),
				"Has on an array":   query.Array[netip.Addr]("peers").Has(gateway),
				"IsNotNull":         query.Col[netip.Addr]("gateway").IsNotNull(),
				"Lt on an Addr":     query.Col[netip.Addr]("addr").Lt(bare.Addr),
				"NULL zero Prefix ": query.Col[netip.Prefix]("subnet").IsNotNull(),
			} {
				got, err := query.Select[netHost](db).Filter(p).All(ctx)
				if err != nil || len(got) != 1 {
					t.Errorf("%s: %d rows, %v; want 1", name, len(got), err)
					continue
				}
				same(name, got[0], nil, full)
			}
			addrs, err := query.Raw[netip.Addr](ctx, db, "SELECT addr FROM net_host ORDER BY addr")
			if want := []netip.Addr{full.Addr, bare.Addr}; err != nil || !reflect.DeepEqual(addrs, want) {
				t.Errorf("Raw[netip.Addr] = %v, %v; want %v", addrs, err, want)
			}
			sorted, err := query.Pluck(ctx, query.Select[netHost](db).OrderBy(query.Asc(query.Col[netip.Prefix]("subnet"))), query.Col[netip.Prefix]("subnet"))
			if want := []netip.Prefix{{}, full.Subnet}; err != nil || !reflect.DeepEqual(sorted, want) {
				t.Errorf("Pluck of a Prefix in order = %v, %v; want NULL first: %v", sorted, err, want)
			}

			full.Gateway, full.Subnet = nil, netip.MustParsePrefix("10.1.0.0/16")
			if err := hosts.Update(ctx, &full); err != nil {
				t.Fatalf("orm Update: %v", err)
			}
			if _, err := query.Update[netHost](db).Set(query.Col[netip.Prefix]("any_prefix").ToNull()).Filter(query.Col[netip.Addr]("addr").Eq(full.Addr)).Exec(ctx); err != nil {
				t.Fatalf("query Update: %v", err)
			}
			full.Any = netip.Prefix{}
			got, err := hosts.Get(ctx, full.Addr)
			same("after updates", got, err, full)

			label := sharedLabel{Name: "edge"}
			if err := orm.NewRepo[sharedLabel](db).Create(ctx, &label); err != nil {
				t.Fatal(err)
			}
			labels, err := orm.AssociationOf[netHost, sharedLabel](db, &full, "Labels")
			if err == nil {
				err = labels.Attach(ctx, &label)
			}
			if err != nil {
				t.Fatalf("Attach: %v", err)
			}
			loaded := []netHost{full}
			if err := orm.Load[netHost, sharedLabel](ctx, db, loaded, "Labels"); err != nil || len(loaded[0].Labels) != 1 || loaded[0].Labels[0] != label {
				t.Errorf("labels = %+v, %v; want %+v", loaded[0].Labels, err, label)
			}
			if ch, err := orm.Diff[netHost](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff after AutoMigrate = %+v, %v; want no changes", ch, err)
			}
		})
	}
}

// TestNetworkTypesThroughCodecAllBackends: with a codec a field of a network type
// is stored the same way on every backend.
func TestNetworkTypesThroughCodecAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "net_encoded")
			t.Cleanup(func() { dropTables(t, b.db, "net_encoded") })
			if err := orm.AutoMigrate[netEncoded](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			n := ipNet(t, "10.0.0.0/8")
			want := netEncoded{Host: netip.MustParseAddr("::1"), Subnet: netip.MustParsePrefix("10.0.0.7/24"), Net: &n}
			repo := orm.NewRepo[netEncoded](b.db)
			if err := repo.Create(ctx, &want); err != nil {
				t.Fatal(err)
			}
			// JSON reads an IPv4 address of the net package back in its 16-byte form.
			if got, err := repo.Get(ctx, want.ID); err != nil || got.Host != want.Host || got.Subnet != want.Subnet || got.Net == nil || got.Net.String() != n.String() {
				t.Errorf("Get = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
