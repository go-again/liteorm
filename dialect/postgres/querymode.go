package postgres

import (
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
)

// In pgx's query modes exec and simple_protocol, the text modes, pgx sends each argument as
// text without knowing the type of the parameter, so it goes by the Go type: it writes a
// []byte as a BYTEA, also to a text or JSON column, and a time to a DATE column in another
// zone than its own. An argument whose text depends on the type of the parameter (see
// textByType) therefore makes LiteORM ask the server for the types, as pgx's mode
// cache_describe does: once for each statement and connection, and without a prepared
// statement that must be there for the next call. In the other modes pgx always asks.

func isTextMode(m pgx.QueryExecMode) bool {
	return m == pgx.QueryExecModeExec || m == pgx.QueryExecModeSimpleProtocol
}

// descriptionCacheSize is how many statements a connection remembers the types of when the
// configuration has no such cache: pgx's own default.
const descriptionCacheSize = 512

// textByType reports whether the text of a depends on the type of the parameter it is for.
// That of a string, a number and a boolean doesn't, but that of a float32 does: a DOUBLE
// PRECISION or NUMERIC parameter gets the float64 it equals. A number for a text column is
// stored as its digits, which the other modes refuse, and a boolean for a JSON column is
// refused here alone.
func textByType(a any) bool {
	switch a.(type) {
	case nil, string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float64:
		return false
	}
	v := reflect.ValueOf(a)
	if v.Kind() != reflect.Pointer {
		return true
	}
	return !v.IsNil() && textByType(v.Elem().Interface())
}

// queryArgs returns args behind the pgx options for a query, and execArgs those for a
// statement without a result. A query that asks for the types of its parameters gets its
// result as text, as others do in a text mode: that can't fail when a column was added
// since the types were cached.
func (r runner) queryArgs(args []any) []any {
	if r.text && slices.ContainsFunc(args, textByType) {
		return append([]any{pgx.QueryExecModeCacheDescribe, pgx.QueryResultFormats{pgx.TextFormatCode}}, args...)
	}
	return withResultFormats(args)
}

func (r runner) execArgs(args []any) []any {
	if r.text && slices.ContainsFunc(args, textByType) {
		return append([]any{pgx.QueryExecModeCacheDescribe}, args...)
	}
	return args
}
