package conformance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"liteorm.org/codec"
	"liteorm.org/orm"
	"liteorm.org/query"
)

func init() {
	codec.Register("oc_hundredth", codec.Func(
		func(v int64) (int64, error) { return v * 100, nil },
		func(v int64) (int64, error) { return v / 100, nil }))
	codec.Register("oc_unset", ocUnset{codec.Func(
		func(v int64) (string, error) { return strconv.FormatInt(v, 10), nil },
		func(v string) (int64, error) { return strconv.ParseInt(v, 10, 64) })})
}

// ocUnset reads NULL as -1.
type ocUnset struct{ codec.Codec }

func (ocUnset) DecodeNull(dst any) error {
	*dst.(*int64) = -1
	return nil
}

type ocTags []string

type ocRow struct {
	ID     int64
	Addr   *netip.Addr    `orm:"addr,codec:text"`
	Tags   []string       `orm:"tags,codec:json"`
	Any    any            `orm:"anything,codec:json"`
	At     *time.Time     `orm:"at,codec:unixtime"`
	Counts map[string]int `orm:"counts,codec:gob"`
	Price  int64          `orm:"price,codec:oc_hundredth"`
	Limit  int64          `orm:"row_limit,codec:oc_unset"`
}

func (ocRow) TableName() string { return "oc_rows" }

// TestOneColumnDecodes: Pluck, Min and Max decode a column as a read of the row does.
func TestOneColumnDecodes(t *testing.T) {
	ctx := context.Background()
	low, high := netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")
	at := time.Unix(1_700_000_000, 0).UTC()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "oc_rows")
			t.Cleanup(func() { dropTables(t, b.db, "oc_rows") })
			if err := orm.AutoMigrate[ocRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ocRow](b.db).CreateInBatches(ctx, []*ocRow{
				{Addr: &low, Tags: []string{"a"}, Any: "x", At: &at, Counts: map[string]int{"n": 1}, Price: 5, Limit: 7},
				{Addr: &high, Price: 6},
			}, 10); err != nil {
				t.Fatal(err)
			}
			if _, err := b.db.ExecContext(ctx, "UPDATE oc_rows SET row_limit = NULL WHERE price = 600"); err != nil {
				t.Fatal(err)
			}
			rows := query.Select[ocRow](b.db).OrderBy(query.Asc(query.Col[int64]("id")))

			ocPluck(t, rows, query.Col[netip.Addr]("addr"), []netip.Addr{low, high})
			ocPluck(t, rows, query.Col[netip.Addr]("addr").Of("oc_rows"), []netip.Addr{low, high})
			ocPluck(t, rows, query.Col[*netip.Addr]("addr"), []*netip.Addr{&low, &high})
			ocPluck(t, rows, query.Col[sql.Null[netip.Addr]]("addr"), []sql.Null[netip.Addr]{{V: low, Valid: true}, {V: high, Valid: true}})
			ocPluck(t, rows, query.Col[[]string]("tags"), [][]string{{"a"}, nil})
			ocPluck(t, rows, query.Col[ocTags]("tags"), []ocTags{{"a"}, nil})
			ocPluck(t, rows, query.Col[any]("tags"), []any{[]string{"a"}, nil})
			ocPluck(t, rows, query.Col[any]("anything"), []any{"x", nil})
			ocPluck(t, rows, query.Col[sql.NullTime]("at"), []sql.NullTime{{Time: at, Valid: true}, {}})
			ocPluck(t, rows, query.Col[map[string]int]("counts"), []map[string]int{{"n": 1}, {}})
			ocPluck(t, rows, query.Col[int32]("price"), []int32{5, 6})
			ocPluck(t, rows, query.Col[int64]("row_limit"), []int64{7, -1})

			// The stored form.
			ocPluck(t, rows, query.Col[sql.NullString]("addr"), []sql.NullString{{String: "10.0.0.1", Valid: true}, {String: "10.0.0.2", Valid: true}})
			ocPluck(t, rows, query.Col[*string]("tags"), []*string{new(`["a"]`), nil})
			ocPluck(t, rows, query.Col[*int64]("at"), []*int64{new(at.Unix()), nil})
			ocPluck(t, rows, query.Col[int64]("price").Unvalidated(), []int64{500, 600})
			ocPluck(t, rows, query.Col[string]("anything").Unvalidated(), nil) // a NULL

			if _, err := query.Pluck(ctx, rows, query.Col[time.Time]("at")); err == nil || !strings.Contains(err.Error(), `"at" is NULL`) {
				t.Errorf("NULL as a time.Time: %v, want an error that names the column", err)
			}

			all, none := query.Select[ocRow](b.db), query.Select[ocRow](b.db).Where("1 = 0")
			ocAgg(t, "Min", query.Min[ocRow, netip.Addr], all, query.Col[netip.Addr]("addr"), low)
			ocAgg(t, "Max", query.Max[ocRow, *netip.Addr], all, query.Col[*netip.Addr]("addr"), &high)
			ocAgg(t, "Max", query.Max[ocRow, time.Time], all, query.Col[time.Time]("at"), at)
			ocAgg(t, "Min", query.Min[ocRow, int64], all, query.Col[int64]("price"), 5)
			ocAgg(t, "Min of none", query.Min[ocRow, netip.Addr], none, query.Col[netip.Addr]("addr"), netip.Addr{})
			ocAgg(t, "Min of none", query.Min[ocRow, int64], none, query.Col[int64]("row_limit"), 0)
			ocAgg(t, "Sum", query.Sum[ocRow, int64], all, query.Col[int64]("price"), 1100)
			ocAgg(t, "CountCol", query.CountCol[ocRow, int64], all, query.Col[int64]("price"), 2)
		})
	}
}

// ocPluck checks what Pluck reads. A nil want expects an error.
func ocPluck[V any](t *testing.T, b *query.SelectBuilder[ocRow], col query.Column[V], want []V) {
	t.Helper()
	got, err := query.Pluck(context.Background(), b, col)
	if want == nil {
		if err == nil {
			t.Errorf("Pluck of a %s = %s, want an error", reflect.TypeFor[V](), ocText(got))
		}
		return
	}
	if err != nil || ocText(got) != ocText(want) {
		t.Errorf("Pluck of a %s = %s, %v; want %s", reflect.TypeFor[V](), ocText(got), err, ocText(want))
	}
}

func ocAgg[V, R any](t *testing.T, name string, f func(context.Context, *query.SelectBuilder[ocRow], query.Column[V]) (R, error), b *query.SelectBuilder[ocRow], col query.Column[V], want R) {
	t.Helper()
	if got, err := f(context.Background(), b, col); err != nil || ocText(got) != ocText(want) {
		t.Errorf("%s of a %s = %s, %v; want %s", name, reflect.TypeFor[V](), ocText(got), err, ocText(want))
	}
}

// ocText is v as text that follows its pointers.
func ocText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
