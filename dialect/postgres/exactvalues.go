package postgres

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
)

// For some parameters pgx sends another value than the program has, without an error: it
// cuts the fraction off a float for an integer, makes a float beyond the range of a REAL
// infinite, and fills up a []byte for a UUID to 16 bytes, or cuts it to them. So a row is
// stored with a wrong value, and a condition finds the wrong rows. The server refuses each
// of them as text, and so do the codecs here.

// exactValues registers the codecs with each connection of a pool built from cfg, before
// the hook that cfg has.
func exactValues(cfg *pgxpool.Config) {
	next := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, pc *pgx.Conn) error {
		m := pc.TypeMap()
		for _, t := range []*pgtype.Type{
			{Name: "int2", OID: pgtype.Int2OID, Codec: exactCodec{pgtype.Int2Codec{}, wholeNumber}},
			{Name: "int4", OID: pgtype.Int4OID, Codec: exactCodec{pgtype.Int4Codec{}, wholeNumber}},
			{Name: "int8", OID: pgtype.Int8OID, Codec: exactCodec{pgtype.Int8Codec{}, wholeNumber}},
			{Name: "float4", OID: pgtype.Float4OID, Codec: exactCodec{pgtype.Float4Codec{}, fitsReal}},
			{Name: "uuid", OID: pgtype.UUIDOID, Codec: exactCodec{pgtype.UUIDCodec{}, wholeUUID}},
		} {
			m.RegisterType(t)
		}
		if next == nil {
			return nil
		}
		return next(ctx, pc)
	}
}

// exactCodec is a codec of pgx that refuses a parameter for which check returns an error.
type exactCodec struct {
	pgtype.Codec
	check func(value any) error
}

func (c exactCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	next := c.Codec.PlanEncode(m, oid, format, value)
	if next == nil || !slices.Contains(checkedTypes, reflect.TypeOf(value)) {
		return next
	}
	return encodeExact{next, c.check}
}

type encodeExact struct {
	next  pgtype.EncodePlan
	check func(value any) error
}

func (p encodeExact) Encode(value any, buf []byte) ([]byte, error) {
	if err := p.check(value); err != nil {
		return nil, fmt.Errorf("%w: %w", liteorm.ErrInvalidArgument, err)
	}
	return p.next.Encode(value, buf)
}

// checkedTypes are the types of the floats and the bytes that a codec is given: those pgx
// wraps a float32, a float64 and a []byte in, and its own.
var checkedTypes = func() []reflect.Type {
	types := []reflect.Type{
		reflect.TypeFor[pgtype.Float4](), reflect.TypeFor[*pgtype.Float4](),
		reflect.TypeFor[pgtype.Float8](), reflect.TypeFor[*pgtype.Float8](),
	}
	for _, v := range []any{float32(0), float64(0), []byte{}} {
		if _, wrapped, ok := pgtype.TryWrapBuiltinTypeEncodePlan(v); ok {
			types = append(types, reflect.TypeOf(wrapped))
		}
	}
	return types
}()

// floatOf returns the float that value holds, and false when it holds none.
func floatOf(value any) (float64, bool) {
	v, ok := value.(pgtype.Float64Valuer)
	if !ok {
		return 0, false
	}
	f, err := v.Float64Value()
	return f.Float64, err == nil && f.Valid
}

// wholeNumber refuses a float that isn't an int64. NaN isn't equal to itself.
func wholeNumber(value any) error {
	if f, ok := floatOf(value); ok && (f != math.Trunc(f) || f < -1<<63 || f >= 1<<63) {
		return fmt.Errorf("%v is not an integer that fits", f)
	}
	return nil
}

// fitsReal refuses a finite float that rounds to an infinite float32.
func fitsReal(value any) error {
	if f, ok := floatOf(value); ok && !math.IsInf(f, 0) && math.IsInf(float64(float32(f)), 0) {
		return fmt.Errorf("%v is out of the range of a REAL", f)
	}
	return nil
}

// wholeUUID refuses bytes that aren't the 16 of a UUID. pgx then sends them as text, which
// they may be the UUID's.
func wholeUUID(value any) error {
	if v := reflect.ValueOf(value); v.Kind() == reflect.Slice && !v.IsNil() && v.Len() != 16 {
		return fmt.Errorf("%d bytes are not a UUID, which has 16", v.Len())
	}
	return nil
}
