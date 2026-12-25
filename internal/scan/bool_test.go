package scan

import (
	"math"
	"strings"
	"testing"
	"time"
)

// TestBoolFromDriverValues: a value that says true is never read as false, and one that
// says neither is an error naming it.
func TestBoolFromDriverValues(t *testing.T) {
	read := func(v any) (bool, error) {
		got, err := Scalars[bool](&valueRows{cols: []string{"on"}, vals: [][]any{{v}}})
		if err != nil {
			return false, err
		}
		type row struct{ On *bool }
		rows, err := All[row](&valueRows{cols: []string{"on"}, vals: [][]any{{v}}}, Mode{})
		if err != nil || *rows[0].On != got[0] {
			t.Errorf("%#v: a *bool field reads %+v, %v; a bool %v", v, rows, err, got[0])
		}
		return got[0], nil
	}
	for want, values := range map[bool][]any{
		true: {
			true, int64(1), int64(-2), uint64(math.MaxUint64), 0.5, float32(1),
			"1", "t", "T", "true", "TRUE", "True", []byte("t"), []byte("TRUE"), []byte{1},
			"2", "1.00", "-0.5", []byte("12.30"), "1e2",
		},
		false: {
			false, int64(0), uint64(0), 0.0,
			"0", "f", "F", "false", "FALSE", "False", []byte("f"), []byte{0},
			"0.00", []byte("0.0"), "-0",
		},
	} {
		for _, v := range values {
			if got, err := read(v); err != nil || got != want {
				t.Errorf("%#v = %v, %v; want %v", v, got, err, want)
			}
		}
	}
	for want, values := range map[string][]any{
		`"abc"`: {"abc", []byte("abc")}, `""`: {"", []byte{}}, `"yes"`: {"yes"}, `"tRUE"`: {"tRUE"},
		`"NaN"`: {"NaN"}, `"0x1"`: {"0x1"}, `"\x02"`: {[]byte{2}}, `"\x00\x01"`: {[]byte{0, 1}},
		"NaN (float64)": {math.NaN()}, "2020-01-02 ": {time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)},
	} {
		for _, v := range values {
			if got, err := read(v); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%#v = %v, %v; want an error naming %s", v, got, err, want)
			}
		}
	}
}
