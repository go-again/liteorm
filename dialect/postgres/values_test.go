package postgres_test

import (
	"context"
	"database/sql"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	liteorm "liteorm.org"
)

// TestTypedDestinations: a column the server sends as text scans into the Go
// and pgtype types it has a value for, as well as into a string.
func TestTypedDestinations(t *testing.T) {
	db := openPG(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	mac, _ := net.ParseMAC("08:00:2b:01:02:03")
	int4 := func(n int32) pgtype.Int4 { return pgtype.Int4{Int32: n, Valid: true} }
	oneToTen := pgtype.Range[pgtype.Int4]{Lower: int4(1), Upper: int4(10), LowerType: pgtype.Inclusive, UpperType: pgtype.Exclusive, Valid: true}
	for _, c := range []struct {
		expr string
		want any
	}{
		{`'{a,"b,c",""}'::text[]`, `{a,"b,c",""}`},
		{`'{a,"b,c",""}'::text[]`, []string{"a", "b,c", ""}},
		{"'{a,NULL}'::text[]", []*string{new("a"), nil}},
		{"NULL::text[]", []string(nil)},
		{"'{a,b}'::text[]", pgtype.FlatArray[string]{"a", "b"}},
		{"'{1,2}'::int8[]", []int64{1, 2}},
		{"'{1,2}'::int4[]", []int64{1, 2}},
		{"'{1,2}'::int4[]", "{1,2}"},
		{"'{{1,2},{3,4}}'::int4[]", [][]int32{{1, 2}, {3, 4}}},
		{"'{0.1,1e300}'::float8[]", []float64{0.1, 1e300}},
		{"'{t,f}'::bool[]", []bool{true, false}},
		{"'{1.50}'::numeric[]", []string{"1.50"}},
		{`ARRAY['\x0102'::bytea]`, [][]byte{{1, 2}}},
		{`ARRAY['{"a": 1}'::jsonb]`, []string{`{"a": 1}`}},
		{"ARRAY['00000000-0000-0000-0000-000000000001'::uuid]", [][16]byte{{15: 1}}},
		{"ARRAY['2026-01-02 03:04:05.123456'::timestamp]", []time.Time{at}},
		{"ARRAY['2026-01-02'::date]", []time.Time{day}},
		{"'[1,10)'::int4range", "[1,10)"},
		{"'[1,10)'::int4range", oneToTen},
		{"'{[1,10)}'::int4multirange", "{[1,10)}"},
		{"'{[1,10)}'::int4multirange", pgtype.Multirange[pgtype.Range[pgtype.Int4]]{oneToTen}},
		{"'1 day'::interval", "1 day"},
		{"'1 mon 2 days 00:00:03'::interval", pgtype.Interval{Months: 1, Days: 2, Microseconds: 3e6, Valid: true}},
		{"'-04:05:06.5'::interval", -(4*time.Hour + 5*time.Minute + 6*time.Second + 500*time.Millisecond)},
		{"'10.0.0.1/8'::inet", "10.0.0.1/8"},
		{"'10.0.0.1/32'::inet", "10.0.0.1"}, // the server leaves a full-length mask out
		{"'10.0.0.1/32'::inet", netip.MustParseAddr("10.0.0.1")},
		{"'10.0.0.1/32'::inet", netip.MustParsePrefix("10.0.0.1/32")},
		{"'10.0.0.1/32'::cidr", "10.0.0.1/32"},
		{"'{10.0.0.1}'::inet[]", []netip.Addr{netip.MustParseAddr("10.0.0.1")}},
		{"'08:00:2b:01:02:03'::macaddr", "08:00:2b:01:02:03"},
		{"'08:00:2b:01:02:03'::macaddr", mac},
		{"'08:00:2b:01:02:03:04:05'::macaddr8", "08:00:2b:01:02:03:04:05"},
		{`'\x6130ff'::bytea`, []byte("a0\xff")},
		{`'\x6130ff'::bytea`, "a0\xff"},
		{`'\x'::bytea`, ""},
		{`'\x6130'::bytea`, byteaText("a0")},
		{`'\x6130'::bytea`, new("a0")},
		{"NULL::bytea", (*string)(nil)},
		{`'\x6130'::bytea`, sql.NullString{String: "a0", Valid: true}},
		{"NULL::bytea", sql.NullString{}},
	} {
		got := reflect.New(reflect.TypeOf(c.want))
		if err := db.QueryRowContext(t.Context(), "SELECT "+c.expr).Scan(got.Interface()); err != nil {
			t.Errorf("%s into %T: %v", c.expr, c.want, err)
			continue
		}
		if v := got.Elem().Interface(); !reflect.DeepEqual(v, c.want) {
			t.Errorf("%s = %#v, want %#v", c.expr, v, c.want)
		}
	}
}

type byteaText string

// A BYTEA column fills the strings of each row, and is NULL only for a pointer.
func TestByteaIntoString(t *testing.T) {
	db := openPG(t)
	rows, err := db.QueryContext(t.Context(), `SELECT * FROM (VALUES (1, 'a'::bytea, 'x'), (2, 'b'::bytea, 'y'), (3, NULL, 'z')) v`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got string
	var n int
	var raw, last string
	for i := 0; rows.Next(); i++ {
		err := rows.Scan(&n, &raw, &last)
		if i == 2 {
			if err == nil || !strings.Contains(err.Error(), "cannot scan NULL into *string") {
				t.Errorf("NULL into a string: err = %v", err)
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got += raw + last
	}
	if got != "axby" {
		t.Errorf("read %q, want axby", got)
	}
}

// oneRow is a RowSource of a single row.
type oneRow struct {
	row  []any
	read bool
}

func (r *oneRow) Next() bool             { first := !r.read; r.read = true; return first }
func (r *oneRow) Values() ([]any, error) { return r.row, nil }
func (r *oneRow) Err() error             { return nil }

// TestNativeArguments: the pgtype types, which are driver.Valuers too, bind as
// themselves in a statement and in a COPY.
func TestNativeArguments(t *testing.T) {
	db := openPG(t)
	ctx := t.Context()
	infinite := pgtype.Date{InfinityModifier: pgtype.Infinity, Valid: true}
	length := pgtype.Interval{Months: 1, Days: 2, Microseconds: 3e6, Valid: true}
	const table = "native_arguments"
	for _, stmt := range []string{"DROP TABLE IF EXISTS " + table, "CREATE TABLE " + table + " (made DATE, length INTERVAL)"} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+table) })

	if _, err := db.ExecContext(ctx, "INSERT INTO "+table+" (made, length) VALUES ($1, $2)", infinite, length); err != nil {
		t.Fatal(err)
	}
	src := &oneRow{row: []any{infinite, length}}
	if _, err := db.Querier().(liteorm.BulkInserter).CopyFrom(ctx, table, []string{"made", "length"}, src); err != nil {
		t.Fatalf("COPY: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE made = 'infinity' AND length = '1 mon 2 days 00:00:03'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("%d rows hold the values, want 2", n)
	}
}
