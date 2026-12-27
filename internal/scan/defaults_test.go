package scan

import (
	"database/sql"
	"reflect"
	"slices"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

type zdLevel int32

// Which defaults an insert writes itself, for a zero value, and which it leaves to the
// server.
func TestZeroDefaults(t *testing.T) {
	for _, tc := range []struct {
		field any // a zero value of the field's type
		tag   string
		rule  zeroRule
		want  any // the field's value, for a zeroConstant
	}{
		{false, `gorm:"default:true"`, zeroConstant, true},
		{false, `gorm:"default:'1'"`, zeroConstant, true},
		{false, `gorm:"default:on"`, zeroLeft, nil},
		{int64(0), `gorm:"default: 18 "`, zeroConstant, int64(18)},
		{int8(0), `gorm:"default:-3"`, zeroConstant, int8(-3)},
		{int8(0), `gorm:"default:300"`, zeroLeft, nil},
		{uint16(0), `gorm:"default:7"`, zeroConstant, uint16(7)},
		{uint16(0), `gorm:"default:-7"`, zeroLeft, nil},
		{zdLevel(0), `gorm:"default:2"`, zeroConstant, zdLevel(2)},
		{int(0), `gorm:"default:nextval('s')"`, zeroLeft, nil},
		{float32(0), `gorm:"default:1.5"`, zeroConstant, float32(1.5)},
		{"", `gorm:"default:active"`, zeroConstant, "active"},
		{"", `gorm:"default:'it''s'"`, zeroConstant, "it's"},
		{"", `gorm:"default:'a\\nb'"`, zeroLeft, nil}, // an escape on some servers
		{"", `gorm:"default:'a'::text"`, zeroLeft, nil},
		{"", `gorm:"default:'"`, zeroLeft, nil},
		{"", `gorm:"default:(gen_random_uuid())"`, zeroLeft, nil},
		{"", `gorm:"default:gen_random_uuid()"`, zeroLeft, nil},
		{"", `gorm:"default:'f(x)'"`, zeroConstant, "f(x)"},
		{"", `gorm:"default:NULL"`, zeroNull, nil},
		{"", `orm:"f,default:null,omitzero"`, zeroNull, nil},
		{"", `gorm:"default:(null)"`, zeroNull, nil},
		{(*string)(nil), `gorm:"default:x"`, zeroConstant, new("x")},
		{(*int)(nil), `gorm:"default:null"`, zeroNull, nil},
		{sql.NullString{}, `gorm:"default:x"`, zeroConstant, sql.NullString{String: "x", Valid: true}},
		{sql.Null[int64]{}, `gorm:"default:4"`, zeroConstant, sql.Null[int64]{V: 4, Valid: true}},
		{time.Time{}, `gorm:"default:'2020-01-01'"`, zeroLeft, nil},
		{[]byte(nil), `gorm:"default:'x'"`, zeroLeft, nil},
		{"", `gorm:"default:x;serializer:json"`, zeroLeft, nil},
		{"", `orm:"f,default:x,omitzero"`, zeroConstant, "x"},
	} {
		typ := reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64]()},
			{Name: "F", Type: reflect.TypeOf(tc.field), Tag: reflect.StructTag(tc.tag)},
		})
		f := planForType(typ).fields[1]
		if f.zero.rule != tc.rule {
			t.Errorf("%T %s: rule %d; want %d", tc.field, tc.tag, f.zero.rule, tc.rule)
			continue
		}
		rv := reflect.New(typ).Elem()
		unset, err := SettleZeros(sqlgen.SQLite, rv, []string{"f"}, nil)
		if err != nil || slices.Equal(unset, []string{"f"}) != (tc.rule == zeroLeft) {
			t.Errorf("%T %s: %q is left to the server, %v", tc.field, tc.tag, unset, err)
		}
		if tc.rule == zeroConstant && !reflect.DeepEqual(rv.Field(1).Interface(), tc.want) {
			t.Errorf("%T %s: the field gets %v, want %v", tc.field, tc.tag, rv.Field(1), tc.want)
		}
	}
}
