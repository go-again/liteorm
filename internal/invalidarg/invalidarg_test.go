package invalidarg

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/typedarg"
)

type score float64

type tag uint64

// ratio is a Valuer over a float.
type ratio struct{ f float64 }

func (r ratio) Value() (driver.Value, error) { return r.f, nil }

type failing struct{}

func (failing) Value() (driver.Value, error) { return nil, errors.New("no value") }

func TestResolve_Refuses(t *testing.T) {
	big, nan := uint64(math.MaxInt64)+1, math.NaN()
	pnan := &nan
	for name, a := range map[string]any{
		"uint64":           big,
		"uint":             uint(math.MaxUint64),
		"named uint64":     tag(big),
		"uintptr":          uintptr(big),
		"pointer":          &big,
		"NaN":              nan,
		"+Inf":             math.Inf(1),
		"-Inf":             math.Inf(-1),
		"float32 NaN":      float32(nan),
		"float32 Inf":      float32(math.Inf(1)),
		"named float":      score(nan),
		"pointer pointer":  &pnan,
		"Valuer":           ratio{nan},
		"sql.NullFloat64":  sql.NullFloat64{Float64: nan, Valid: true},
		"sql.Null pointer": &sql.Null[float64]{V: nan, Valid: true},
		"sql.NamedArg":     sql.Named("x", nan),
	} {
		_, err := Resolve([]any{1, a}, nil)
		if !errors.Is(err, Err) {
			t.Errorf("%s: err = %v, want it to match Err", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "argument 2 is ") {
			t.Errorf("%s: err = %q, want it to name argument 2", name, err)
		}
	}
}

func TestResolve_Accepts(t *testing.T) {
	var nilFloat *float64
	var nilValuer *sql.NullFloat64
	args := []any{
		nil, "NaN", []byte("x"), true, 1, int64(math.MinInt64), uint64(math.MaxInt64), uint8(255),
		math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, float32(1.5), math.Copysign(0, -1),
		time.Time{}, nilFloat, nilValuer, ratio{1.5}, failing{}, sql.NullFloat64{Float64: math.NaN()},
		sql.Named("x", 1), []float64{math.NaN()}, struct{ F float64 }{math.NaN()},
	}
	if _, err := Resolve(args, nil); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if _, err := Resolve(nil, nil); err != nil {
		t.Fatalf("no arguments: %v", err)
	}
}

func TestResolveRow(t *testing.T) {
	_, err := ResolveRow([]string{"id", "score"}, []any{1, math.NaN()}, nil)
	if want := `liteorm: invalid argument: the value of column "score" is NaN`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if _, err := ResolveRow([]string{"id"}, []any{1, math.NaN()}, nil); !errors.Is(err, Err) {
		t.Fatalf("a value beyond the columns: err = %v, want it to match Err", err)
	}
	if _, err := ResolveRow([]string{"id", "score"}, []any{1, 2.5}, nil); err != nil {
		t.Fatal(err)
	}
}

// amount is a Valuer over text, with a pointer receiver.
type amount struct{ s string }

func (a *amount) Value() (driver.Value, error) { return a.s, nil }

// list yields something that is not a driver.Value.
type list []string

func (l list) Value() (driver.Value, error) { return []string(l), nil }

func TestResolve_Values(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	r, n := ratio{1.5}, 7
	pr := &r
	var nilAmount *amount
	keep := func(v driver.Valuer) bool { _, ok := v.(sql.NullInt32); return ok }
	for name, c := range map[string]struct{ in, want any }{
		"Valuer":              {r, 1.5},
		"pointer to a Valuer": {pr, 1.5},
		"pointer pointer":     {&pr, 1.5},
		"pointer receiver":    {&amount{"9.50"}, "9.50"},
		"sql.Null":            {sql.Null[time.Time]{V: at, Valid: true}, at},
		"named":               {sql.Named("x", r), sql.Named("x", 1.5)},
		"named plain":         {sql.Named("x", 1), sql.Named("x", 1)},
		"plain pointer":       {&n, &n},
		"nil pointer":         {nilAmount, nilAmount},
		"no value":            {sql.NullString{}, sql.NullString{}},
		"failing":             {failing{}, failing{}},
		"not a driver.Value":  {list{"a"}, list{"a"}},
		"native":              {sql.NullInt32{Int32: 3, Valid: true}, sql.NullInt32{Int32: 3, Valid: true}},
		"plain":               {"text", "text"},
	} {
		in := []any{0, c.in}
		got, err := Resolve(in, keep)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(got, []any{0, c.want}) {
			t.Errorf("%s: resolved to %#v, want %#v", name, got[1], c.want)
		}
		if !reflect.DeepEqual(in[1], c.in) {
			t.Errorf("%s: Resolve modified its input", name)
		}
	}
	plain := []any{1, "x", &n, sql.NullString{}}
	if got, _ := Resolve(plain, nil); &got[0] != &plain[0] {
		t.Error("Resolve copied arguments it does not change")
	}
}

// TestResolve_Marked: the value inside a mark is resolved and checked like any
// other, once, and keeps the mark.
func TestResolve_Marked(t *testing.T) {
	v := &counting{}
	args, err := Resolve([]any{typedarg.Arg{Role: typedarg.Compared, V: v}, sql.Named("p", typedarg.Arg{V: v})}, nil)
	if err != nil || v.calls != 2 {
		t.Fatalf("Resolve: %v after %d calls of Value, want one per argument", err, v.calls)
	}
	if want := (typedarg.Arg{Role: typedarg.Compared, V: "v"}); args[0] != want {
		t.Errorf("resolved to %#v, want %#v", args[0], want)
	}
	if n := args[1].(sql.NamedArg); n.Value != (typedarg.Arg{V: "v"}) {
		t.Errorf("resolved to %#v", n)
	}
	if _, err := Resolve([]any{typedarg.Arg{V: ratio{math.NaN()}}}, nil); !errors.Is(err, Err) {
		t.Errorf("a marked NaN: %v, want %v", err, Err)
	}
	native := func(driver.Valuer) bool { return true }
	if args, _ := Resolve([]any{typedarg.Arg{V: v}}, native); args[0] != (typedarg.Arg{V: v}) {
		t.Errorf("a native type was resolved to %#v", args[0])
	}
}

// TestResolve_Unsigned: a number marked for an unsigned column goes to the driver, without
// the mark.
func TestResolve_Unsigned(t *testing.T) {
	big := uint64(math.MaxUint64)
	a := typedarg.Mark(typedarg.Unsigned, &big)
	args, err := Resolve([]any{a, sql.Named("p", a)}, func(driver.Valuer) bool { return true })
	if want := []any{big, sql.Named("p", big)}; err != nil || !reflect.DeepEqual(args, want) {
		t.Errorf("resolved to %#v, %v; want %#v", args, err, want)
	}
}

type counting struct{ calls int }

func (c *counting) Value() (driver.Value, error) { c.calls++; return "v", nil }
