package codec_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/codec"
)

func builtin(t *testing.T, name string) codec.Codec {
	t.Helper()
	c, ok := codec.Get(name)
	if !ok {
		t.Fatalf("codec %q is not registered", name)
	}
	return c
}

// TestBuiltinDecodeForms: json and gob read a column a driver returns as text
// or as bytes alike, and leave the field alone when it is empty or NULL.
func TestBuiltinDecodeForms(t *testing.T) {
	for _, name := range []string{"json", "gob"} {
		c := builtin(t, name)
		encoded, err := c.Encode([]string{"a", "b"})
		if err != nil {
			t.Fatal(err)
		}
		var raw []byte
		switch e := encoded.(type) {
		case string:
			raw = []byte(e)
		case []byte:
			raw = e
		}
		for form, src := range map[string]any{"bytes": raw, "text": string(raw)} {
			var got []string
			if err := c.Decode(src, &got); err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
				t.Errorf("%s from %s = %v, %v", name, form, got, err)
			}
		}
		for form, src := range map[string]any{"NULL": nil, "empty bytes": []byte{}, "empty text": ""} {
			got := []string{"kept"}
			if err := c.Decode(src, &got); err != nil || len(got) != 1 || got[0] != "kept" {
				t.Errorf("%s from %s = %v, %v; want the field untouched", name, form, got, err)
			}
		}
	}
}

// TestUnixTimeDecodeForms: unixtime reads integer and float columns, leaves
// the field alone on NULL, and rejects text.
func TestUnixTimeDecodeForms(t *testing.T) {
	c := builtin(t, "unixtime")
	want := time.Unix(1700000000, 0).UTC()
	for _, src := range []any{int64(1700000000), float64(1700000000.9)} {
		var got time.Time
		if err := c.Decode(src, &got); err != nil || !got.Equal(want) {
			t.Errorf("Decode(%T) = %v, %v; want %v", src, got, err, want)
		}
		var ptr *time.Time
		if err := c.Decode(src, &ptr); err != nil || ptr == nil || !ptr.Equal(want) {
			t.Errorf("Decode(%T) into a pointer = %v, %v; want %v", src, ptr, err, want)
		}
	}
	kept := want
	if err := c.Decode(nil, &kept); err != nil || !kept.Equal(want) {
		t.Errorf("Decode(nil) = %v, %v; want the field untouched", kept, err)
	}
	err := c.Decode("1700000000", new(time.Time))
	if err == nil || err.Error() != "codec: unixtime needs an integer, got string" {
		t.Errorf("Decode(string) = %v", err)
	}
	if err := c.Decode(int64(1), new(int)); err == nil || !strings.Contains(err.Error(), "unixtime dst is *int") {
		t.Errorf("Decode into *int = %v", err)
	}
}
