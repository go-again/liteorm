package goclass

import "testing"

func TestOf(t *testing.T) {
	for goType, want := range map[string]Class{
		"bool": Bool,
		"int8": NarrowInt, "int16": NarrowInt, "int32": NarrowInt,
		"uint8": NarrowInt, "uint16": NarrowInt, "uint32": NarrowInt,
		"int": WideInt, "int64": WideInt, "uint": WideInt, "uint64": WideInt,
		"float32": Float, "float64": Float,
		"[]byte":    Bytes,
		"time.Time": Time,
		"string":    Text, "": Text, "*int64": Text, "Int64": Text, "[]string": Text, "json.RawMessage": Text,
	} {
		if got := Of(goType); got != want {
			t.Errorf("Of(%q) = %d, want %d", goType, got, want)
		}
	}
}

func TestInteger(t *testing.T) {
	want := map[Class]bool{Text: false, Bool: false, NarrowInt: true, WideInt: true, Float: false, Bytes: false, Time: false}
	if len(want) != int(Count) {
		t.Fatalf("test covers %d classes, want %d", len(want), Count)
	}
	for c, w := range want {
		if c.Integer() != w {
			t.Errorf("Class(%d).Integer() = %v, want %v", c, c.Integer(), w)
		}
	}
}
