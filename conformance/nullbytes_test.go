package conformance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// deviceBlob is a byte-slice type of the program's own.
type deviceBlob []byte

// byteDevice has a field of each kind of named byte-slice type.
type byteDevice struct {
	ID      int64
	OwnerID int64            `orm:"owner_id"`
	IP      net.IP           `orm:"ip"`
	MAC     net.HardwareAddr `orm:"mac"`
	Doc     json.RawMessage  `orm:"doc"`
	Blob    deviceBlob       `orm:"data"`
}

func (byteDevice) TableName() string { return "byte_devices" }

type byteOwner struct {
	ID      int64
	Name    string       `orm:"name,size:64"`
	Devices []byteDevice `orm:"fk:owner_id"`
	Spares  []byteDevice `orm:"m2m:byte_owner_spares"`
}

func (byteOwner) TableName() string { return "byte_owners" }

// netDevice stores net.IP and net.HardwareAddr in the network-address columns of
// a backend that has them.
type netDevice struct {
	ID  int64
	IP  net.IP           `orm:"ip,type:inet"`
	MAC net.HardwareAddr `orm:"mac,type:macaddr"`
}

func (netDevice) TableName() string { return "net_devices" }

// TestNullIntoNamedBytesAllBackends: NULL reads into a field of a named
// byte-slice type (net.IP, net.HardwareAddr, json.RawMessage, a program's own)
// as the nil slice, in every read path and with strict scanning, and a value
// reads as the bytes written.
func TestNullIntoNamedBytesAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, strict := range []bool{false, true} {
		for _, b := range singleConnBackends(t, liteorm.WithStrictScan(strict)) {
			name := string(b.id)
			if strict {
				name += "/strict"
			}
			t.Run(name, func(t *testing.T) {
				db := b.db
				tables := []string{"byte_owner_spares", "byte_devices", "byte_owners"}
				dropTables(t, db, tables...)
				t.Cleanup(func() { dropTables(t, db, tables...) })
				if err := orm.AutoMigrateAll(ctx, db, []any{byteOwner{}, byteDevice{}}); err != nil {
					t.Fatal(err)
				}
				owner := byteOwner{Name: "o"}
				if err := orm.NewRepo[byteOwner](db).Create(ctx, &owner); err != nil {
					t.Fatal(err)
				}
				full := byteDevice{
					OwnerID: owner.ID, IP: net.IPv4(10, 0, 0, 9).To4(), MAC: net.HardwareAddr{0, 1, 2, 3, 4, 5},
					Doc: json.RawMessage(`{"a":1}`), Blob: deviceBlob{0, 0xff, 7},
				}
				bare := byteDevice{OwnerID: owner.ID}
				devices := orm.NewRepo[byteDevice](db)
				for _, d := range []*byteDevice{&full, &bare} {
					if err := devices.Create(ctx, d); err != nil {
						t.Fatal(err)
					}
					if err := orm.Attach(ctx, db, "Spares", &owner, d); err != nil {
						t.Fatal(err)
					}
				}
				want := map[int64]byteDevice{full.ID: full, bare.ID: bare}
				check := func(path string, got []byteDevice, err error) {
					t.Helper()
					if err != nil || len(got) != 2 {
						t.Errorf("%s = %+v, %v; want 2 devices", path, got, err)
						return
					}
					for _, g := range got {
						sameDevice(t, path, g, want[g.ID])
					}
				}

				all, err := query.Select[byteDevice](db).All(ctx)
				check("Select", all, err)
				var iterated []byteDevice
				for d, err := range query.Select[byteDevice](db).Iter(ctx) {
					if err != nil {
						t.Errorf("Iter: %v", err)
						break
					}
					iterated = append(iterated, d)
				}
				check("Iter", iterated, nil)
				raw, err := query.Raw[byteDevice](ctx, db, "SELECT id, owner_id, ip, mac, doc, data FROM byte_devices")
				check("Raw", raw, err)
				found, err := devices.Find(ctx)
				check("orm Find", found, err)
				for _, d := range []byteDevice{full, bare} {
					got, err := devices.Get(ctx, d.ID)
					check("orm Get", []byteDevice{got, d}, err)
				}
				owners, err := orm.NewRepo[byteOwner](db).Find(ctx)
				if err != nil || len(owners) != 1 {
					t.Fatalf("orm Find owners = %+v, %v", owners, err)
				}
				if err := orm.Load[byteOwner, byteDevice](ctx, db, owners, "Devices"); err != nil {
					t.Errorf("Load has-many: %v", err)
				}
				check("Load has-many", owners[0].Devices, nil)
				if err := orm.LoadPath(ctx, db, owners, "Spares"); err != nil {
					t.Errorf("LoadPath many-to-many: %v", err)
				}
				check("LoadPath many-to-many", owners[0].Spares, nil)
				if f := db.Dialect().Features(); f.Has(dialect.FeatReturning) || f.Has(dialect.FeatOutput) {
					back, err := query.Update[byteDevice](db).Set(query.Col[int64]("owner_id").To(owner.ID)).Where("id <> ?", 0).Returning(ctx)
					check("Returning", back, err)
				}

				ips, err := query.Raw[net.IP](ctx, db, "SELECT ip FROM byte_devices WHERE ip IS NULL")
				if err != nil || len(ips) != 1 || ips[0] != nil {
					t.Errorf("Raw[net.IP] of NULL = %v, %v; want one nil", ips, err)
				}
				docs, err := query.Pluck(ctx, query.Select[byteDevice](db).Where("id = ?", bare.ID), query.Col[json.RawMessage]("doc"))
				if err != nil || len(docs) != 1 || docs[0] != nil {
					t.Errorf("Pluck of NULL = %v, %v; want one nil", docs, err)
				}
				mac := net.HardwareAddr{9}
				if err := db.QueryRowContext(ctx, "SELECT mac FROM byte_devices WHERE mac IS NULL").Scan(&mac); err != nil || mac != nil {
					t.Errorf("QueryRowContext Scan of NULL = %v, %v; want nil", mac, err)
				}
			})
		}
	}
}

// sameDevice reports a device read back other than the one written. A
// json.RawMessage is compared as JSON, since a backend may store it in a JSON
// column that reformats it.
func sameDevice(t *testing.T, path string, got, want byteDevice) {
	t.Helper()
	nilsAgree := (got.IP == nil) == (want.IP == nil) && (got.MAC == nil) == (want.MAC == nil) &&
		(got.Doc == nil) == (want.Doc == nil) && (got.Blob == nil) == (want.Blob == nil)
	if !nilsAgree || got.ID != want.ID || got.OwnerID != want.OwnerID || !got.IP.Equal(want.IP) && want.IP != nil ||
		!bytes.Equal(got.MAC, want.MAC) || !sameJSON(got.Doc, want.Doc) || !bytes.Equal(got.Blob, want.Blob) {
		t.Errorf("%s: device %d = %+v, want %+v", path, want.ID, got, want)
	}
}

func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ax, _ := json.Marshal(x)
	bx, _ := json.Marshal(y)
	return bytes.Equal(ax, bx)
}

// TestNullIntoNetworkColumns: where a backend has network-address columns,
// net.IP and net.HardwareAddr read NULL from them as the nil slice, and a value
// as the address written.
func TestNullIntoNetworkColumns(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			if _, ok := db.Dialect().(dialect.NativeTypeMapper); !ok {
				t.Skip("the backend has no network-address columns")
			}
			dropTables(t, db, "net_devices")
			t.Cleanup(func() { dropTables(t, db, "net_devices") })
			if err := orm.AutoMigrate[netDevice](ctx, db); err != nil {
				t.Fatal(err)
			}
			full := netDevice{IP: net.IPv4(10, 0, 0, 9), MAC: net.HardwareAddr{0, 1, 2, 3, 4, 5}}
			bare := netDevice{}
			devices := orm.NewRepo[netDevice](db)
			for _, d := range []*netDevice{&full, &bare} {
				if err := devices.Create(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			for _, w := range []netDevice{full, bare} {
				got, err := devices.Get(ctx, w.ID)
				if err != nil || (got.IP == nil) != (w.IP == nil) || !got.IP.Equal(w.IP) && w.IP != nil || (got.MAC == nil) != (w.MAC == nil) || !bytes.Equal(got.MAC, w.MAC) {
					t.Errorf("orm Get %d = %+v, %v; want %+v", w.ID, got, err, w)
				}
			}
			ips, err := query.Raw[net.IP](ctx, db, "SELECT ip FROM net_devices ORDER BY id")
			if err != nil || len(ips) != 2 || !ips[0].Equal(full.IP) || ips[1] != nil {
				t.Errorf("Raw[net.IP] = %v, %v; want %v and nil", ips, err, full.IP)
			}
			all, err := query.Select[netDevice](db).All(ctx)
			if err != nil || len(all) != 2 {
				t.Errorf("Select = %+v, %v", all, err)
			}
		})
	}
}
