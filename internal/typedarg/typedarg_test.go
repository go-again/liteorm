package typedarg

import (
	"database/sql"
	"reflect"
	"slices"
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
		"date":          {Date, at, Arg{Kind: Date, V: at}},
		"time of day":   {TimeOfDay, &at, Arg{Kind: TimeOfDay, V: at}},
		"instant":       {Instant, at, Arg{Kind: Instant, V: at}},
		"text date":     {Date, "2026-01-02", "2026-01-02"},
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

// TestPlace: every argument that may bind as a time gets the role, whatever holds
// it, and keeps its kind; Plain gives back what was passed.
func TestPlace(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	null := sql.NullTime{Time: at, Valid: true}
	args := []any{at, &at, null, Arg{Kind: DateTime, V: at}, sql.Named("p", at), sql.Named("q", Arg{Kind: Date, V: at}), "x", int64(1), nil, []byte("b"), code("c")}
	given := slices.Clone(args)
	Place(args, Compared)
	want := []any{
		Arg{Role: Compared, V: at}, Arg{Role: Compared, V: &at}, Arg{Role: Compared, V: null}, Arg{Kind: DateTime, Role: Compared, V: at},
		sql.Named("p", Arg{Role: Compared, V: at}), sql.Named("q", Arg{Kind: Date, Role: Compared, V: at}),
		"x", int64(1), nil, []byte("b"), Arg{Role: Compared, V: code("c")},
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("Place = %#v, want %#v", args, want)
	}
	plain := Plain(args)
	given[3], given[5] = at, sql.Named("q", at) // marked before
	if !reflect.DeepEqual(plain, given) {
		t.Errorf("Plain = %#v, want %#v", plain, given)
	}
	Place(args, Written)
	if got := args[0].(Arg); got.Role != Written || got.V != any(at) {
		t.Errorf("placed again = %#v", got)
	}
}

// TestArgValue: a mark is transparent to a driver that knows nothing of it.
func TestArgValue(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	for _, c := range []struct{ v, want any }{{at, at}, {&at, at}, {sql.NullTime{Time: at, Valid: true}, at}, {sql.NullTime{}, nil}, {code("c"), "c"}} {
		if got, err := (Arg{Role: Written, V: c.v}).Value(); err != nil || got != c.want {
			t.Errorf("Value of %#v = %#v, %v; want %#v", c.v, got, err, c.want)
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

func TestRoleString(t *testing.T) {
	for r, want := range map[Role]string{Unknown: "unknown", Compared: "compared", Written: "written", Role(7): "Role(7)"} {
		if r.String() != want {
			t.Errorf("Role(%d) = %q, want %q", uint8(r), r, want)
		}
	}
}

func TestKindString(t *testing.T) {
	for k, want := range map[Kind]string{None: "none", DateTime: "datetime", VarChar: "varchar", Date: "date", TimeOfDay: "time", Instant: "instant", Unsigned: "unsigned", Bits: "bits", Single: "single", Kind(99): "Kind(99)"} {
		if k.String() != want {
			t.Errorf("Kind(%d) = %q, want %q", uint8(k), k, want)
		}
	}
}
