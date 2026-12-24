package scan

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/codec"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

type level int8

type stamp time.Time

type encoded struct {
	ID    int64
	Lvl   level          `orm:"lvl,codec:sqltype_echo"`
	Opt   *level         `orm:"opt,codec:sqltype_echo"`
	Null  sql.NullString `orm:"nul,codec:sqltype_echo"`
	Any   any            `orm:"anything,codec:sqltype_echo"`
	Plain string
}

// echoCodec stores the Go type of what it is given to encode.
type echoCodec struct{}

func (echoCodec) Encode(v any) (any, error) { return reflect.TypeOf(v).String(), nil }
func (echoCodec) Decode(any, any) error     { return nil }

func init() { codec.Register("sqltype_echo", echoCodec{}) }

// TestEncodeArgGivesTheFieldType: the codec is always given a value of the
// field's own type, as an insert gives it, whatever form of it the caller has.
func TestEncodeArgGivesTheFieldType(t *testing.T) {
	l, i := level(1), 1
	for _, c := range []struct {
		col  string
		v    any
		want any
	}{
		{"lvl", l, "scan.level"},
		{"lvl", &l, "scan.level"},
		{"lvl", int64(1), "scan.level"},
		{"lvl", uint8(1), "scan.level"},
		{"lvl", sql.NullInt64{Int64: 1, Valid: true}, "scan.level"},
		{"lvl", sql.NullInt64{}, nil},
		{"lvl", nil, nil},
		{"opt", 1, "*scan.level"},
		{"opt", &i, "*scan.level"},
		{"opt", (*level)(nil), nil},
		{"nul", "x", "sql.NullString"},
		{"anything", 5, "int"},
		{"plain", 5, 5},
		{"nope", 5, 5},
	} {
		got, err := encodeFor[encoded](c.col, c.v)
		if err != nil || got != c.want {
			t.Errorf("EncodeArg(%s, %#v) = %#v, %v; want %#v", c.col, c.v, got, err, c.want)
		}
	}
	for _, c := range []struct {
		v    any
		want string
	}{{300, "overflows a field of type scan.level"}, {uint8(200), "overflows"}, {"x", "is not a value of the field"}, {1.5, "is not a value of the field"}} {
		if _, err := encodeFor[encoded]("lvl", c.v); err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "liteorm: encode column") {
			t.Errorf("EncodeArg(lvl, %#v): err = %v, want it to contain %q", c.v, err, c.want)
		}
	}
}

func TestKindsMatch(t *testing.T) {
	type pair struct{ v, field any }
	for _, c := range []pair{
		{int64(0), uint8(0)}, {level(0), 0}, {0, float32(0)}, {"", new(string)}, {sql.NullTime{}, stamp{}}, {time.Time{}, sql.Null[time.Time]{}},
		{[]byte{}, sql.RawBytes{}}, {[]string{}, [2]string{}}, {sql.Null[level]{}, 0},
	} {
		if !KindsMatch(reflect.TypeOf(c.v), reflect.TypeOf(c.field)) {
			t.Errorf("%T does not match a %T field", c.v, c.field)
		}
	}
	for _, c := range []pair{
		{0, false}, {false, 0}, {"", 0}, {0, ""}, {0.5, 0}, {"", time.Time{}}, {time.Time{}, 0}, {"", []byte{}}, {[]byte{}, ""}, {"", []string{}}, {[]string{}, ""},
	} {
		if KindsMatch(reflect.TypeOf(c.v), reflect.TypeOf(c.field)) {
			t.Errorf("%T matches a %T field", c.v, c.field)
		}
	}
}

// TestMarkArgsCopies: marking the caller's key values leaves them as they are.
func TestMarkArgsCopies(t *testing.T) {
	type keyed struct {
		Code string `orm:"code,pk,type:varchar(5)"`
	}
	in := []any{"a"}
	out := MarkArgs[keyed](sqlgen.MSSQL, []string{"code"}, in)
	if in[0] != "a" || out[0] != any(typedarg.Arg{Kind: typedarg.VarChar, V: "a"}) {
		t.Errorf("MarkArgs = %#v from %#v", out, in)
	}
	if got := MarkArgs[keyed](nil, []string{"code"}, in); got[0] != "a" {
		t.Errorf("MarkArgs with no dialect = %#v", got)
	}
}

func encodeFor[T any](col string, v any) (any, error) {
	f, ok := FieldsOf[T]().Of(col)
	if !ok {
		return v, nil
	}
	return f.Encode(sqlgen.SQLite, v)
}
