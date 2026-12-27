package conformance_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// txKey is a key whose text has a prefix, read by a method of the pointer.
type txKey struct{ raw string }

func (k txKey) MarshalText() ([]byte, error) { return []byte("node:" + k.raw), nil }

func (k *txKey) UnmarshalText(b []byte) error {
	raw, ok := strings.CutPrefix(string(b), "node:")
	if !ok {
		return errors.New("a key without node:")
	}
	k.raw = raw
	return nil
}

type txNode struct {
	ID     txKey       `orm:"id,pk,codec:text"`
	Addr   *netip.Addr `orm:"addr,codec:text,unique"`
	Seen   netip.Addr  `orm:"seen,codec:text"`
	IP     net.IP      `gorm:"column:ip;serializer:text"`
	Must   net.IP      `orm:"must,codec:text,notnull"`
	Ports  []txPort    `orm:"fk:node_id"`
	Groups []txGroup   `orm:"m2m:tx_node_groups"`
}

type txPort struct {
	ID     int64
	NodeID *txKey  `orm:"node_id,codec:text"`
	Port   int     `orm:"port_no"`
	Node   *txNode `orm:"fk:node_id"`
}

type txGroup struct {
	ID txKey `orm:"id,pk,size:40,codec:text"`
}

func (txNode) TableName() string  { return "tx_nodes" }
func (txPort) TableName() string  { return "tx_ports" }
func (txGroup) TableName() string { return "tx_groups" }

type txBad struct {
	ID    int64
	Addrs []netip.Addr `orm:"addrs,codec:text"`
}

func (txBad) TableName() string { return "tx_bads" }

// TestTextCodecColumns: the text codec stores keys, addresses and the values of any type
// with a text form, in every statement and relation.
func TestTextCodecColumns(t *testing.T) {
	ctx := context.Background()
	v4, v6 := netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd7a::1")
	a, z := txKey{"a"}, txKey{"z"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			tables := []string{"tx_node_groups", "tx_ports", "tx_groups", "tx_nodes"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(orm.AutoMigrateAll(ctx, db, []any{txNode{}, txPort{}, txGroup{}}, orm.WithForeignKeys()))
			must(orm.AutoMigrateAll(ctx, db, []any{txNode{}, txPort{}, txGroup{}}, orm.WithForeignKeys()))
			nodes, ports := orm.NewRepo[txNode](db), orm.NewRepo[txPort](db)
			must(nodes.Create(ctx, &txNode{ID: a, Addr: &v4, Seen: v6, IP: net.ParseIP("10.0.0.1"), Must: net.ParseIP("10.0.0.2")}))
			must(nodes.Create(ctx, &txNode{ID: z}))
			for i, k := range []*txKey{&a, &a, &z, nil} {
				must(ports.Create(ctx, &txPort{NodeID: k, Port: i}))
			}
			if err := nodes.Create(ctx, &txNode{ID: txKey{"dup"}, Addr: &v4}); !liteorm.IsUniqueViolation(err) {
				t.Errorf("an address that is taken: %v, want ErrUnique", err)
			}

			got, err := nodes.Get(ctx, a)
			if err != nil || got.ID != a || got.Addr == nil || *got.Addr != v4 || got.Seen != v6 || got.IP.String() != "10.0.0.1" || got.Must.String() != "10.0.0.2" {
				t.Errorf("Get = %+v, %v", got, err)
			}
			empty, err := nodes.Get(ctx, z)
			if err != nil || empty.Addr != nil || empty.Seen.IsValid() || empty.IP != nil || len(empty.Must) != 0 {
				t.Errorf("the empty node = %+v, %v", empty, err)
			}
			for cond, want := range map[string]int64{
				"addr IS NULL": 1, "seen = ''": 1, "ip IS NULL": 1, "must = ''": 1, "id = 'node:a'": 1, "addr = '100.64.0.1'": 1,
			} {
				if n, err := nodes.Where(cond).Count(ctx); n != want || err != nil {
					t.Errorf("%s: %d rows, %v; want %d", cond, n, err, want)
				}
			}

			id, addr, node := query.Col[txKey]("id"), query.Col[netip.Addr]("addr"), query.Col[txKey]("node_id")
			for name, p := range map[string]query.Predicate{
				"key":     id.Eq(a),
				"address": addr.Eq(v4),
				"pointer": query.Col[*netip.Addr]("addr").Eq(&v4),
				"In":      addr.In(v6, v4),
				"Ne":      id.Ne(z),
			} {
				if rows, err := nodes.Filter(p).Find(ctx); err != nil || len(rows) != 1 || rows[0].ID != a {
					t.Errorf("%s: %+v, %v; want node a", name, rows, err)
				}
			}
			if _, err := nodes.Filter(addr.Gt(v4)).Find(ctx); err == nil || !strings.Contains(err.Error(), "order") {
				t.Errorf("an order of text forms: %v, want an error", err)
			}
			if rows, err := nodes.GetMany(ctx, a, z); err != nil || len(rows) != 2 {
				t.Errorf("GetMany = %+v, %v", rows, err)
			}
			joined, err := query.Select[txPort](db).InnerJoin("tx_nodes", "tx_nodes.id = tx_ports.node_id").Filter(node.Eq(a)).All(ctx)
			if err != nil || len(joined) != 2 || *joined[0].NodeID != a {
				t.Errorf("a join = %+v, %v; want two ports of a", joined, err)
			}

			groups, err := orm.AssociationOf[txNode, txGroup](db, &got, "Groups")
			must(err)
			must(orm.NewRepo[txGroup](db).Create(ctx, &txGroup{ID: txKey{"g"}}))
			must(groups.Attach(ctx, &txGroup{ID: txKey{"g"}}))
			all, err := nodes.Preload("Ports").Preload("Groups").OrderBy(query.Asc(id)).Find(ctx)
			if err != nil || len(all) != 2 || len(all[0].Ports) != 2 || len(all[1].Ports) != 1 || len(all[0].Groups) != 1 || all[0].Groups[0].ID != (txKey{"g"}) || len(all[1].Groups) != 0 {
				t.Errorf("preloaded = %+v, %v", all, err)
			}
			withNode, err := ports.Preload("Node").OrderBy(query.Asc(query.Col[int]("port_no"))).Find(ctx)
			if err != nil || len(withNode) != 4 || withNode[0].Node == nil || withNode[0].Node.ID != a || withNode[3].Node != nil {
				t.Errorf("belongs-to = %+v, %v", withNode, err)
			}

			got.Addr = &v6
			must(nodes.Update(ctx, &got))
			if _, err := query.Update[txNode](db).Set(addr.To(v4), query.Col[net.IP]("ip").To(nil)).Filter(id.Eq(a)).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			if again, err := nodes.Get(ctx, a); err != nil || *again.Addr != v4 || again.IP != nil {
				t.Errorf("after the update = %+v, %v", again, err)
			}
			must(nodes.Upsert(ctx, &txNode{ID: a, Addr: &v6}, query.OnConflict("id").DoUpdate("addr")))
			stored, err := query.Pluck(ctx, query.Select[txNode](db).Where("addr IS NOT NULL"), query.Col[string]("addr").Unvalidated())
			if err != nil || !slices.Equal(stored, []string{"fd7a::1"}) {
				t.Errorf("addresses after the upsert: %v, %v", stored, err)
			}

			if err := orm.AutoMigrate[txBad](ctx, db); err == nil || !strings.Contains(err.Error(), "MarshalText") || !strings.Contains(err.Error(), "Addrs") {
				t.Errorf("a type without a text form: %v", err)
			}
			if _, err := query.Select[txBad](db).Filter(query.Col[[]netip.Addr]("addrs").Eq(nil)).All(ctx); err == nil || !strings.Contains(err.Error(), "MarshalText") {
				t.Errorf("a type without a text form in a query: %v", err)
			}
		})
	}
}
