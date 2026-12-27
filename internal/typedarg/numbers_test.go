package typedarg

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"reflect"
	"testing"
)

type (
	count  uint64
	serial struct {
		v     any
		err   error
		calls *int
	}
)

func (s serial) Value() (driver.Value, error) { *s.calls++; return s.v, s.err }

// TestMark_Unsigned: a number above math.MaxInt64 is marked in every form it comes in, any
// other value is not, and Value runs once.
func TestMark_Unsigned(t *testing.T) {
	const big = uint64(math.MaxInt64 + 1)
	n, small, calls := big, uint64(math.MaxInt64), 0
	pn := &n
	marked := Arg{Kind: Unsigned, V: big}
	for name, v := range map[string]any{
		"uint64": big, "uint": uint(big), "uintptr": uintptr(big), "named": count(big), "pointer": pn, "pointer pointer": &pn,
		"sql.Null": sql.Null[uint64]{V: big, Valid: true}, "sql.Null of a named type": &sql.Null[count]{V: count(big), Valid: true},
		"Valuer": serial{v: big, calls: &calls}, "pointer to a Valuer": &serial{v: big, calls: &calls},
	} {
		if got := Mark(Unsigned, v); got != marked {
			t.Errorf("%s: %#v, want it marked", name, got)
		}
		if n, ok := AboveInt64(v); !ok || n != big {
			t.Errorf("AboveInt64 of %s = %d, %v", name, n, ok)
		}
	}
	var none *uint64
	failed := serial{err: errors.New("no value"), calls: &calls}
	for _, v := range []any{nil, none, small, &small, uint(1), count(1), int64(-1), "x", 1.5, []byte("x"), []uint64{big}, struct{ N uint64 }{big},
		sql.Null[uint64]{V: big}, sql.Null[uint64]{V: 1, Valid: true}, failed, serial{calls: &calls}} {
		if got := Mark(Unsigned, v); !reflect.DeepEqual(got, v) {
			t.Errorf("%#v became %#v", v, got)
		}
		if _, ok := AboveInt64(v); ok {
			t.Errorf("AboveInt64 of %#v is true", v)
		}
	}
	for _, v := range []any{"text", small} {
		calls = 0
		if got := Mark(Unsigned, serial{v: v, calls: &calls}); got != v || calls != 1 {
			t.Errorf("a Valuer of %v became %#v after %d calls of Value, want its value after one", v, got, calls)
		}
	}
}

// TestMark_Bits: the bytes of up to 64 bits are marked as the number they are.
func TestMark_Bits(t *testing.T) {
	type raw []byte
	for _, c := range []struct {
		v    any
		want uint64
	}{{[]byte{0x31}, 0x31}, {raw{0x0a, 0xbc}, 0xabc}, {bytes.Repeat([]byte{0xff}, 8), math.MaxUint64}, {make([]byte, 3), 0}} {
		if got, want := Mark(Bits, c.v), (Arg{Kind: Unsigned, V: c.want}); got != want {
			t.Errorf("%#v became %#v, want %#v", c.v, got, want)
		}
	}
	for _, v := range []any{nil, []byte(nil), []byte{}, make([]byte, 9), "1", true, int64(5), uint64(5)} {
		if got := Mark(Bits, v); !reflect.DeepEqual(got, v) {
			t.Errorf("%#v became %#v", v, got)
		}
	}
}

// TestMark_Single: a float becomes the closest one of single precision.
func TestMark_Single(t *testing.T) {
	type price float64
	f := 0.1
	for _, v := range []any{0.1, float32(0.1), &f, price(0.1), sql.NullFloat64{Float64: 0.1, Valid: true}, sql.Null[float64]{V: 0.1, Valid: true}} {
		if got := Mark(Single, v); got != float64(float32(0.1)) {
			t.Errorf("%#v became %#v", v, got)
		}
	}
	if got := Mark(Single, 3.4028235e38); got != math.MaxFloat32 {
		t.Errorf("the largest number became %#v", got)
	}
	for _, v := range []any{nil, "0.1", int64(5), 1e39, math.Inf(1), sql.NullFloat64{}, []byte("0.1"), []float64{0.1}} {
		if got := Mark(Single, v); !reflect.DeepEqual(got, v) {
			t.Errorf("%#v became %#v", v, got)
		}
	}
}
