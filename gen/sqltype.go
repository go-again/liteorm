package gen

import (
	"regexp"
	"slices"
	"strings"
)

// sqlToGo maps an information_schema / pragma SQL type name to a Go type for the
// generated column V. It is deliberately coarse and dialect-tolerant (all
// integer widths → int64, any type it does not know → string), so the same type
// name behaves the same regardless of which backend was introspected — re-type
// the generated struct field if you need a narrower type. (The sqlc plugin
// keeps a separate, sqlc-precise map, because there the same name carries an
// engine-specific width.)
//
// The name is matched word by word, case-insensitively, after any (…) length,
// precision or modifier list is dropped, so varchar(255), tinyint(1) and
// int unsigned keep their base type, while interval, point, int4range, json
// and other names that merely contain a known word map to string. Arrays, by
// a [] suffix, an ARRAY word or a leading underscore (a Postgres element
// udt_name such as _int4), map to string. Note: MySQL bool is tinyint(1),
// reported as "tinyint", so it maps to int64.
func sqlToGo(sqlType string) string {
	t := strings.ToLower(strings.TrimSpace(sqlType))
	if strings.Contains(t, "[") || strings.HasPrefix(t, "_") {
		return "string"
	}
	words := strings.Fields(parenGroup.ReplaceAllString(t, " "))
	has := func(set map[string]bool) bool {
		return slices.ContainsFunc(words, func(w string) bool { return set[w] })
	}
	switch {
	case slices.Contains(words, "array") || t == "bit varying":
		return "string"
	case has(intWords):
		return "int64"
	case has(boolWords):
		return "bool"
	case has(floatWords):
		return "float64"
	case slices.ContainsFunc(words, isStringWord):
		return "string"
	case slices.ContainsFunc(words, isBytesWord):
		return "[]byte"
	case has(timeWords):
		return "time.Time"
	default:
		return "string"
	}
}

// parenGroup matches a (…) length, precision or modifier list in a type name.
var parenGroup = regexp.MustCompile(`\([^)]*\)`)

var (
	intWords = map[string]bool{
		"int": true, "integer": true, "tinyint": true, "smallint": true, "mediumint": true, "middleint": true, "bigint": true,
		"int1": true, "int2": true, "int3": true, "int4": true, "int8": true,
		"serial": true, "smallserial": true, "bigserial": true, "serial2": true, "serial4": true, "serial8": true,
	}
	boolWords  = map[string]bool{"bit": true, "bool": true, "boolean": true}
	floatWords = map[string]bool{
		"float": true, "float4": true, "float8": true, "real": true, "double": true, "numeric": true, "decimal": true,
	}
	timeWords = map[string]bool{
		"date": true, "datetime": true, "datetime2": true, "smalldatetime": true, "datetimeoffset": true,
		"time": true, "timetz": true, "timestamp": true, "timestamptz": true,
	}
)

// isStringWord reports a character or text type word: char, varchar, nvarchar,
// character, text, mediumtext, clob, uuid and the like.
func isStringWord(w string) bool {
	return strings.HasSuffix(w, "char") || w == "character" || strings.HasSuffix(w, "text") ||
		strings.HasSuffix(w, "clob") || w == "uuid"
}

// isBytesWord reports a binary type word: blob, longblob, binary, varbinary, bytea.
func isBytesWord(w string) bool {
	return strings.HasSuffix(w, "blob") || strings.HasSuffix(w, "binary") || w == "bytea"
}
