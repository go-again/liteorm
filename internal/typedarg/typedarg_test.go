package typedarg

import (
	"database/sql"
	"testing"
	"time"
)

type code string

func TestMark(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	s := "x"
	for name, c := range map[string]struct {
		k    Kind
		v    any
		want any
	}{
		"time":          {DateTime, at, Arg{Kind: DateTime, V: at}},
		"pointer":       {DateTime, &at, Arg{Kind: DateTime, V: at}},
		"NullTime":      {DateTime, sql.NullTime{Time: at, Valid: true}, Arg{Kind: DateTime, V: at}},
		"string":        {VarChar, "x", Arg{Kind: VarChar, V: "x"}},
		"named string":  {VarChar, code("x"), Arg{Kind: VarChar, V: "x"}},
		"string ptr":    {VarChar, &s, Arg{Kind: VarChar, V: "x"}},
		"no kind":       {None, at, at},
		"NULL":          {DateTime, nil, nil},
		"invalid Null":  {DateTime, sql.NullTime{}, sql.NullTime{}},
		"not a time":    {DateTime, "x", "x"},
		"not a string":  {VarChar, int64(3), int64(3)},
		"unknown kind":  {Kind(9), "x", "x"},
		"nil *time":     {DateTime, (*time.Time)(nil), (*time.Time)(nil)},
		"nil NullTime*": {DateTime, (*sql.NullTime)(nil), (*sql.NullTime)(nil)},
	} {
		if got := Mark(c.k, c.v); got != c.want {
			t.Errorf("%s: Mark(%v, %#v) = %#v, want %#v", name, c.k, c.v, got, c.want)
		}
	}
}

func TestPlain(t *testing.T) {
	args := []any{1, Arg{Kind: VarChar, V: "x"}}
	got := Plain(args)
	if got[0] != 1 || got[1] != "x" {
		t.Errorf("Plain = %#v", got)
	}
	if _, ok := args[1].(Arg); !ok {
		t.Error("Plain modified its input")
	}
	same := []any{1, "x"}
	if out := Plain(same); &out[0] != &same[0] {
		t.Error("Plain copied args without a mark")
	}
}

func TestKindString(t *testing.T) {
	for k, want := range map[Kind]string{None: "none", DateTime: "datetime", VarChar: "varchar", Kind(7): "Kind(7)"} {
		if k.String() != want {
			t.Errorf("Kind(%d) = %q, want %q", uint8(k), k, want)
		}
	}
}
