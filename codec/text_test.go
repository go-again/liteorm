package codec_test

import (
	"encoding"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

// textKey reads and writes its text with a prefix, by methods of the pointer.
type textKey struct{ raw string }

func (k *textKey) MarshalText() ([]byte, error) { return []byte("key:" + k.raw), nil }

func (k *textKey) UnmarshalText(b []byte) error {
	raw, ok := strings.CutPrefix(string(b), "key:")
	if !ok {
		return errors.New("no key")
	}
	k.raw = raw
	return nil
}

type textOut struct{}

func (textOut) MarshalText() ([]byte, error) { return nil, nil }

type textIn struct{}

func (*textIn) UnmarshalText([]byte) error { return nil }

// TestTextCodec: a value is stored as its MarshalText and read back by UnmarshalText,
// whether the methods are those of the type or of the pointer, and through pointers.
func TestTextCodec(t *testing.T) {
	c := builtin(t, "text")
	addr := netip.MustParseAddr("fe80::1%eth0")
	paddr, key := &addr, textKey{"a"}
	for _, tc := range []struct {
		v    any
		want any
	}{
		{addr, "fe80::1%eth0"},
		{&addr, "fe80::1%eth0"},
		{&paddr, "fe80::1%eth0"},
		{netip.Addr{}, ""},
		{&netip.Addr{}, ""},
		{netip.MustParsePrefix("10.0.0.0/8"), "10.0.0.0/8"},
		{net.ParseIP("10.0.0.1"), "10.0.0.1"},
		{key, "key:a"},
		{&key, "key:a"},
		{textKey{}, "key:"},
		{*big.NewInt(1 << 60), "1152921504606846976"},
		{time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC), "2026-01-02T03:04:05.000000006Z"},
		{(*netip.Addr)(nil), nil},
		{(*textKey)(nil), nil},
	} {
		enc, err := c.Encode(tc.v)
		if err != nil || enc != tc.want {
			t.Errorf("Encode(%#v) = %#v, %v; want %#v", tc.v, enc, err, tc.want)
			continue
		}
		if tc.want == nil {
			continue
		}
		for _, src := range []any{enc, []byte(enc.(string))} {
			dst := reflect.New(reflect.TypeOf(tc.v))
			if err := c.Decode(src, dst.Interface()); err != nil {
				t.Errorf("Decode(%T %q) into %s: %v", src, src, dst.Type(), err)
				continue
			}
			if back, err := c.Encode(dst.Elem().Interface()); err != nil || back != tc.want {
				t.Errorf("Decode(%T %q) into %s reads %q, %v", src, src, dst.Type(), back, err)
			}
		}
	}

	var n big.Int
	if err := c.Decode(int64(42), &n); err != nil || n.Int64() != 42 {
		t.Errorf("Decode of a number = %v, %v; want 42", &n, err)
	}
	kept := textKey{"kept"}
	for _, src := range []any{"", "other", 1.5} {
		if err := c.Decode(src, &kept); err == nil || kept.raw != "kept" {
			t.Errorf("Decode(%v) = %v, %v; want the type's error and the field untouched", src, kept, err)
		}
	}
	if err := c.Decode(nil, &kept); err != nil || kept.raw != "kept" {
		t.Errorf("Decode(nil) = %v, %v; want the field untouched", kept, err)
	}
}

// TestTextCodecType: a type without a text form both ways is an error that names the type
// and the method.
func TestTextCodecType(t *testing.T) {
	c := builtin(t, "text")
	for _, tc := range []struct {
		dst  any
		want []string
	}{
		{new(string), []string{"string", "no MarshalText"}},
		{new([]netip.Addr), []string{"[]netip.Addr", "no MarshalText"}},
		{new(*textOut), []string{"*codec_test.textOut", "no UnmarshalText"}},
		{new(textIn), []string{"textIn", "no MarshalText"}},
		{new(encoding.TextMarshaler), []string{"encoding.TextMarshaler", "can't read"}},
	} {
		err := c.Decode("x", tc.dst)
		for _, w := range tc.want {
			if err == nil || !strings.HasPrefix(err.Error(), "codec: text ") || !strings.Contains(err.Error(), w) {
				t.Errorf("Decode into %T: %v; want it to say %q", tc.dst, err, w)
			}
		}
	}
	if enc, err := c.Encode("a"); err == nil || !strings.Contains(err.Error(), "string has no MarshalText") {
		t.Errorf("Encode of a string = %v, %v; want an error", enc, err)
	}
}
