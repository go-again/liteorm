package invalidarg

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

type score float64

type tag uint64

// ratio is a Valuer over a float.
type ratio struct{ f float64 }

func (r ratio) Value() (driver.Value, error) { return r.f, nil }

type failing struct{}

func (failing) Value() (driver.Value, error) { return nil, errors.New("no value") }

func TestCheck_Refuses(t *testing.T) {
	big, nan := uint64(math.MaxInt64)+1, math.NaN()
	pnan := &nan
	for name, a := range map[string]any{
		"uint64":           big,
		"uint":             uint(math.MaxUint64),
		"named uint64":     tag(big),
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
		err := Check([]any{1, a})
		if !errors.Is(err, Err) {
			t.Errorf("%s: err = %v, want it to match Err", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "argument 2 is ") {
			t.Errorf("%s: err = %q, want it to name argument 2", name, err)
		}
	}
}

func TestCheck_Accepts(t *testing.T) {
	var nilFloat *float64
	var nilValuer *sql.NullFloat64
	args := []any{
		nil, "NaN", []byte("x"), true, 1, int64(math.MinInt64), uint64(math.MaxInt64), uint8(255),
		math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, float32(1.5), math.Copysign(0, -1),
		time.Time{}, nilFloat, nilValuer, ratio{1.5}, failing{}, sql.NullFloat64{Float64: math.NaN()},
		sql.Named("x", 1), []float64{math.NaN()}, struct{ F float64 }{math.NaN()},
	}
	if err := Check(args); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if err := Check(nil); err != nil {
		t.Fatalf("no arguments: %v", err)
	}
}

func TestCheckRow(t *testing.T) {
	err := CheckRow([]string{"id", "score"}, []any{1, math.NaN()})
	if want := `liteorm: invalid argument: the value of column "score" is NaN`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if err := CheckRow([]string{"id"}, []any{1, math.NaN()}); !errors.Is(err, Err) {
		t.Fatalf("a value beyond the columns: err = %v, want it to match Err", err)
	}
	if err := CheckRow([]string{"id", "score"}, []any{1, 2.5}); err != nil {
		t.Fatal(err)
	}
}
