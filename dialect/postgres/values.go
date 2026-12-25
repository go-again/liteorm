package postgres

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// firstUserOID is the first OID a server gives a type created after its
// installation; every built-in type's is below it.
const firstUserOID = 16384

// resultFormats asks the server for the text form of the built-in array, range,
// multirange, interval, network-address, geometric, bit-string and tsvector
// columns, the ones generated code reads into a string, and for every other type's
// form pgx prefers, which is the binary one for most. pgx scans the text form
// into the same destinations as the binary one, and into a string too, which
// then holds the value as the server prints it.
//
// pgx takes a type the map leaves out as text, so the map lists every type with
// a binary form.
var resultFormats = sync.OnceValue(func() pgx.QueryResultFormatsByOID {
	types := pgtype.NewMap()
	formats := pgx.QueryResultFormatsByOID{}
	for oid := range uint32(firstUserOID) {
		t, ok := types.TypeForOID(oid)
		if !ok || types.FormatCodeForOID(oid) != pgx.BinaryFormatCode {
			continue
		}
		switch t.Codec.(type) {
		case *pgtype.ArrayCodec, *pgtype.RangeCodec, *pgtype.MultirangeCodec, pgtype.IntervalCodec, pgtype.InetCodec, pgtype.MacaddrCodec,
			pgtype.PointCodec, pgtype.LineCodec, pgtype.LsegCodec, pgtype.BoxCodec, pgtype.PathCodec, pgtype.PolygonCodec, pgtype.CircleCodec,
			pgtype.BitsCodec, pgtype.TSVectorCodec:
			formats[oid] = pgx.TextFormatCode
		default:
			formats[oid] = pgx.BinaryFormatCode
		}
	}
	return formats
})

// withResultFormats returns args behind the query option that sets the result
// formats.
func withResultFormats(args []any) []any {
	return append([]any{resultFormats()}, args...)
}

// byteaString scans a BYTEA value into a string, or through pointers to one, of
// which NULL sets the outermost to nil.
type byteaString struct{ dst reflect.Value }

func (b *byteaString) ScanBytes(v []byte) error {
	dst := b.dst
	if v == nil {
		if dst.Kind() != reflect.Pointer {
			return fmt.Errorf("postgres: cannot scan NULL into *%s", dst.Type())
		}
		dst.SetZero()
		return nil
	}
	for dst.Kind() == reflect.Pointer {
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	dst.SetString(string(v))
	return nil
}

// byteaDests returns dest with each destination of the columns cols that is a string,
// or a pointer to one, replaced by a byteaString. A destination that scans itself
// stays. It never modifies dest.
func byteaDests(dest []any, cols []int) []any {
	out := dest
	for _, i := range cols {
		if i >= len(dest) {
			break
		}
		if _, ok := dest[i].(sql.Scanner); ok || dest[i] == nil {
			continue
		}
		dst := reflect.ValueOf(dest[i])
		if dst.Kind() != reflect.Pointer || dst.IsNil() {
			continue
		}
		t := dst.Type().Elem()
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.String {
			continue
		}
		if &out[0] == &dest[0] {
			out = slices.Clone(dest)
		}
		out[i] = &byteaString{dst.Elem()}
	}
	return out
}

// goTypes looks up the Go types pgx has a Postgres type for. Its first lookup
// builds the index the later ones only read, so it is made here.
var goTypes = sync.OnceValue(func() *pgtype.Map {
	m := pgtype.NewMap()
	m.TypeForValue(nil)
	return m
})

// nativeValuer reports whether pgx encodes v by its Go type, as it does the
// pgtype types, without calling its Value, or is to decide how a wallClock goes.
func nativeValuer(v driver.Valuer) bool {
	if _, ok := v.(wallClock); ok {
		return true
	}
	_, ok := goTypes().TypeForValue(v)
	return ok
}
