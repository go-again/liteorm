package query

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// point is a struct that scans itself from one column.
type point struct{ X, Y int64 }

func (p *point) Scan(src any) error {
	n, ok := src.(int64)
	if !ok {
		return errors.New("point: want an int64")
	}
	p.X, p.Y = n, -n
	return nil
}

// stamp is a struct that only writes itself; it reads as a row of its fields.
type stamp struct{ N int64 }

func (stamp) Value() (driver.Value, error) { return int64(0), nil }

func resultSession(cols []string, data ...[]any) *fakeSession {
	return &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows { return &fakeRows{cols: cols, data: data} }}
}

// TestRawScalar: Raw of a type that is no row struct reads the one column of the
// result into it, as Pluck does.
func TestRawScalar(t *testing.T) {
	ctx := context.Background()
	one := []string{"v"}
	ints, err := Raw[int64](ctx, resultSession(one, []any{int64(1)}, []any{int64(2)}), "q")
	if err != nil || !slices.Equal(ints, []int64{1, 2}) {
		t.Errorf("int64 = %v, %v", ints, err)
	}
	flags, err := Raw[bool](ctx, resultSession(one, []any{int64(1)}, []any{int64(0)}), "q")
	if err != nil || !slices.Equal(flags, []bool{true, false}) {
		t.Errorf("bool = %v, %v", flags, err)
	}
	at := time.Unix(5, 0)
	times, err := Raw[time.Time](ctx, resultSession(one, []any{at}), "q")
	if err != nil || len(times) != 1 || !times[0].Equal(at) {
		t.Errorf("time.Time = %v, %v", times, err)
	}
	names, err := Raw[sql.NullString](ctx, resultSession(one, []any{"a"}, []any{nil}), "q")
	if err != nil || !slices.Equal(names, []sql.NullString{{String: "a", Valid: true}, {}}) {
		t.Errorf("sql.NullString = %v, %v", names, err)
	}
	points, err := Raw[point](ctx, resultSession(one, []any{int64(3)}), "q")
	if err != nil || !slices.Equal(points, []point{{3, -3}}) {
		t.Errorf("Scanner struct = %v, %v", points, err)
	}
	ptrs, err := Raw[*bool](ctx, resultSession(one, []any{nil}), "q")
	if err != nil || len(ptrs) != 1 || ptrs[0] != nil {
		t.Errorf("*bool = %v, %v; want one nil", ptrs, err)
	}
	stamps, err := Raw[stamp](ctx, resultSession([]string{"n"}, []any{int64(7)}), "q")
	if err != nil || !slices.Equal(stamps, []stamp{{7}}) {
		t.Errorf("Valuer struct = %v, %v; want its field filled", stamps, err)
	}
}

// TestRawScalarErrors: a scalar read of several columns is an error naming their
// number, with rows or without; so is a pointer to a row struct.
func TestRawScalarErrors(t *testing.T) {
	ctx := context.Background()
	two := []string{"a", "b"}
	for name, sess := range map[string]*fakeSession{"rows": resultSession(two, []any{int64(1), int64(2)}), "no rows": resultSession(two)} {
		_, rawErr := Raw[int64](ctx, sess, "q")
		_, scanErr := Raw[sql.NullInt64](ctx, sess, "q")
		_, pluckErr := PluckExpr[tuser, int64](ctx, Select[tuser](sess), "a, b")
		for call, err := range map[string]error{"Raw[int64]": rawErr, "Raw[sql.NullInt64]": scanErr, "PluckExpr": pluckErr} {
			if err == nil || !strings.Contains(err.Error(), "the result has 2") {
				t.Errorf("%s, %s: %v; want an error naming the 2 columns", call, name, err)
			}
		}
	}
	if _, err := Raw[*tuser](ctx, resultSession([]string{"id"}, []any{int64(1)}), "q"); err == nil || !strings.Contains(err.Error(), "not a struct") {
		t.Errorf("pointer to a row struct: %v", err)
	}
}

// TestReturningOfScannerModel: a model that implements sql.Scanner is still read
// as a row by Returning.
func TestReturningOfScannerModel(t *testing.T) {
	sess := resultSession([]string{"x", "y"}, []any{int64(1), int64(2)})
	got, err := Update[point](sess).Set(Col[int64]("x").ToExpr("1")).Where("y = 2").Returning(context.Background())
	if err != nil || !slices.Equal(got, []point{{1, 2}}) {
		t.Errorf("Returning = %v, %v", got, err)
	}
}
