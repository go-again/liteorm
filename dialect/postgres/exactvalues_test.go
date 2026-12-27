package postgres_test

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

type halfCelsius float64

type integerRow struct {
	ID    int64
	Small float64 `orm:"small,type:smallint"`
	Usual float32 `orm:"usual,type:integer"`
	Big   float64 `orm:"big,type:bigint"`
}

func (integerRow) TableName() string { return "pg_integer_rows" }

// TestExactValues: a value reaches a parameter of another type as what it is, or not at all,
// in every query mode: a float an integer, a float64 a REAL, and bytes a UUID.
func TestExactValues(t *testing.T) {
	for _, mode := range []string{"", "cache_describe", "describe_exec", "exec", "simple_protocol"} {
		t.Run(cmp.Or(mode, "default"), func(t *testing.T) {
			db := openWith(t, mode)
			floatForInteger(t, db, mode)
			floatForReal(t, db)
			bytesForUUID(t, db)
		})
	}
}

func floatForInteger(t *testing.T, db *liteorm.DB, mode string) {
	ctx := t.Context()
	half := 2.5
	for _, typ := range []string{"smallint", "integer", "bigint"} {
		for _, v := range []any{2.5, float32(-0.5), halfCelsius(2.5), &half, pgtype.Float8{Float64: 2.5, Valid: true}, &pgtype.Float4{Float32: 2.5, Valid: true}, pgtype.Float8{Float64: math.NaN(), Valid: true}, 1e19, -1e19} {
			if got, err := query.Raw[int64](ctx, db, "SELECT CAST($1 AS "+typ+")", v); err == nil {
				t.Errorf("%T(%v) as a %s is %v, want an error", v, v, typ, got)
			}
		}
		for _, v := range []any{2.0, float32(2), halfCelsius(2), pgtype.Float8{Float64: 2, Valid: true}} {
			if got, err := query.Raw[int64](ctx, db, "SELECT CAST($1 AS "+typ+")", v); err != nil || !slices.Equal(got, []int64{2}) {
				t.Errorf("%T(%v) as a %s is %v, %v, want 2", v, v, typ, got, err)
			}
		}
		if got, err := query.Raw[*int64](ctx, db, "SELECT CAST($1 AS "+typ+")", (*float64)(nil)); err != nil || got[0] != nil {
			t.Errorf("a nil *float64 as a %s is %v, %v, want NULL", typ, got, err)
		}
		if got, err := query.Raw[bool](ctx, db, "SELECT 2 = ANY(CAST($1 AS "+typ+"[]))", []float64{1, 2.5}); err == nil {
			t.Errorf("2 = ANY of 1 and 2.5 as %s is %v, want an error", typ, got)
		}
		if got, err := query.Raw[bool](ctx, db, "SELECT 2 = ANY(CAST($1 AS "+typ+"[]))", []float64{1, 2}); err != nil || !got[0] {
			t.Errorf("2 = ANY of 1 and 2 as %s is %v, %v, want true", typ, got, err)
		}
	}
	if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS pg_integer_rows"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE pg_integer_rows (id bigint PRIMARY KEY, small smallint, usual integer, big bigint)"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = db.ExecContext(ctx, "DROP TABLE pg_integer_rows") }()
	repo := query.NewRepo[integerRow](db)
	for _, n := range []int{1, 1000} { // the second goes by COPY
		rows := make([]integerRow, n)
		for i := range rows {
			rows[i] = integerRow{ID: int64(i + 1), Small: 1, Usual: 2, Big: 3}
		}
		rows[n-1].Usual = 2.5
		if err := repo.InsertMany(ctx, rows); err == nil {
			t.Errorf("2.5 was stored in an integer, with %d rows", n)
		}
	}
	if n, err := query.Select[integerRow](db).Count(ctx); err != nil || n != 0 {
		t.Errorf("%d rows, %v, want none", n, err)
	}
	if mode != "exec" && mode != "simple_protocol" { // where the server is the one to refuse it
		// The ends of a bigint: the least is a float, and 2^63 is one too many.
		if got, err := query.Raw[int64](ctx, db, "SELECT CAST($1 AS bigint)", float64(-1<<63)); err != nil || got[0] != -1<<63 {
			t.Errorf("-2^63 is %v, %v", got, err)
		}
		if got, err := query.Raw[int64](ctx, db, "SELECT CAST($1 AS bigint)", float64(1<<63)); err == nil {
			t.Errorf("2^63 is %v, want an error", got)
		}
		if _, err := query.Raw[int64](ctx, db, "SELECT CAST($1 AS integer)", 2.5); !errors.Is(err, liteorm.ErrInvalidArgument) {
			t.Errorf("2.5 for an integer: %v, want ErrInvalidArgument", err)
		}
	}
}

func floatForReal(t *testing.T, db *liteorm.DB) {
	ctx := t.Context()
	for _, v := range []float64{1e39, -1e39, math.MaxFloat64} {
		if got, err := query.Raw[float64](ctx, db, "SELECT CAST($1 AS real)", v); err == nil {
			t.Errorf("%v as a real is %v, want an error", v, got)
		}
	}
	for v, want := range map[any]float64{0.5: 0.5, math.MaxFloat32: math.MaxFloat32, float32(-2): -2, int64(3): 3} {
		if got, err := query.Raw[float64](ctx, db, "SELECT CAST($1 AS real)::double precision", v); err != nil || got[0] != want {
			t.Errorf("%v as a real is %v, %v, want %v", v, got, err, want)
		}
	}
}

func bytesForUUID(t *testing.T, db *liteorm.DB) {
	ctx := t.Context()
	const text = "b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	id := []byte{0xb0, 0xee, 0xbc, 0x99, 0x9c, 0x0b, 0x4e, 0xf8, 0xbb, 0x6d, 0x6b, 0xb9, 0xbd, 0x38, 0x0a, 0x11}
	for _, v := range []any{id, &id, [16]byte(id), text, []byte(text)} {
		if got, err := query.Raw[string](ctx, db, "SELECT CAST($1 AS uuid)::text", v); err != nil || got[0] != text {
			t.Errorf("a %T as a uuid is %v, %v, want %s", v, got, err, text)
		}
	}
	if got, err := query.Raw[*string](ctx, db, "SELECT CAST($1 AS uuid)::text", []byte(nil)); err != nil || got[0] != nil {
		t.Errorf("a nil []byte as a uuid is %v, %v, want NULL", got, err)
	}
	for _, v := range []any{id[:15], []byte{}, [][]byte{id, id[:4]}} {
		stmt := "SELECT CAST($1 AS uuid)::text"
		if _, list := v.([][]byte); list {
			stmt = "SELECT CAST($1 AS uuid[])::text"
		}
		if got, err := query.Raw[string](ctx, db, stmt, v); err == nil {
			t.Errorf("%v as a uuid is %v, want an error", v, got)
		}
	}
}
