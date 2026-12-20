package orm

import (
	"database/sql"
	"database/sql/driver"
	"math"
	"reflect"
	"testing"
	"time"
)

// ptrValuer implements driver.Valuer on its pointer only.
type ptrValuer struct{ n int32 }

func (p *ptrValuer) Value() (driver.Value, error) { return int64(p.n), nil }

type code string

func TestRelationKey(t *testing.T) {
	u := uint(7)
	var nilU *uint
	pv := ptrValuer{n: 7}
	at := time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)
	atLocal := at.In(time.FixedZone("UTC+3", 3*3600))
	atMono := time.Now()
	cases := []struct {
		name string
		in   reflect.Value
		want any
	}{
		{"int64", reflect.ValueOf(int64(7)), int64(7)},
		{"int32", reflect.ValueOf(int32(7)), int64(7)},
		{"uint", reflect.ValueOf(uint(7)), int64(7)},
		{"uint8", reflect.ValueOf(uint8(7)), int64(7)},
		{"*uint", reflect.ValueOf(&u), int64(7)},
		{"nil *uint", reflect.ValueOf(nilU), nil},
		{"nil", reflect.ValueOf(nil), nil},
		{"NullInt16", reflect.ValueOf(sql.NullInt16{Int16: 7, Valid: true}), int64(7)},
		{"NullInt16 NULL", reflect.ValueOf(sql.NullInt16{}), nil},
		{"NullInt32", reflect.ValueOf(sql.NullInt32{Int32: 7, Valid: true}), int64(7)},
		{"Null[int64]", reflect.ValueOf(sql.Null[int64]{V: 7, Valid: true}), int64(7)},
		{"Null[int64] NULL", reflect.ValueOf(sql.Null[int64]{}), nil},
		{"*NullInt64 nil", reflect.ValueOf((*sql.NullInt64)(nil)), nil},
		{"pointer-receiver Valuer", reflect.ValueOf(&pv).Elem(), int64(7)},
		{"NullString", reflect.ValueOf(sql.NullString{String: "a", Valid: true}), "a"},
		{"named string", reflect.ValueOf(code("a")), "a"},
		{"[]byte", reflect.ValueOf([]byte("a")), "a"},
		{"array", reflect.ValueOf([2]byte{1, 2}), [2]byte{1, 2}},
		{"time UTC", reflect.ValueOf(at), at},
		{"time other zone", reflect.ValueOf(atLocal), at},
		{"*time", reflect.ValueOf(&atLocal), at},
		{"NullTime", reflect.ValueOf(sql.NullTime{Time: atLocal, Valid: true}), at},
		{"time with monotonic reading", reflect.ValueOf(atMono), atMono.Round(0).UTC()},
	}
	for _, c := range cases {
		got, err := relationKey(c.in)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: relationKey = %#v, want %#v", c.name, got, c.want)
		}
	}

	if _, err := relationKey(reflect.ValueOf(uint64(math.MaxInt64) + 1)); err == nil {
		t.Error("uint64 past MaxInt64: want an overflow error")
	}
	if _, err := relationKey(reflect.ValueOf([]int{1})); err == nil {
		t.Error("[]int: want a not-comparable error")
	}
}
