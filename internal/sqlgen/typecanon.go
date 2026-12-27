package sqlgen

import (
	"strconv"
	"strings"

	"liteorm.org/internal/typedarg"
)

// Column type canonicalization (dialect.ColumnTypeCanonicalizer). Each map folds
// every spelling the dialect's ColumnType renders and every spelling its catalog
// reports for the same type onto one token.

func (sqliteDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(sqliteTypeCanon, raw)
}

// DeclaredKind reports a DATE, which holds the text of a date. SQLite stores what it is given
// whatever the type, so a date with a time of day would be one that its own functions, and
// other programs, don't take for a date.
func (sqliteDialect) DeclaredKind(sqlType string) typedarg.Kind {
	if strings.EqualFold(strings.TrimSpace(sqlType), "date") {
		return typedarg.Date
	}
	return typedarg.None
}

// NumericHoldsInteger says that a NUMERIC column stores integers as an INTEGER one does.
func (sqliteDialect) NumericHoldsInteger() bool { return true }

func (postgresDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(postgresTypeCanon, raw)
}

// CanonicalColumnType folds MySQL spellings like the other dialects, except
// that a DATETIME, TIMESTAMP or TIME keeps its fractional-seconds precision
// ("datetime" and "datetime(0)" are one type, "datetime(6)" another) and each
// BLOB size is its own type, so a column too narrow for what liteorm declares
// is reported as a change. UNSIGNED is no part of a type. Where the server has no JSON type, JSON is the text
// type it is an alias of.
func (d mysqlDialect) CanonicalColumnType(raw string) (string, bool) {
	raw = strings.TrimSuffix(strings.ToLower(raw), " unsigned")
	c, ok := canonicalColumnType(mysqlTypeCanon, raw)
	if d.NoJSONType && c == "json" {
		return "text", true
	}
	if !ok || !mysqlTemporal[c] {
		return c, ok
	}
	precision := "0"
	if i, j := strings.IndexByte(raw, '('), strings.IndexByte(raw, ')'); i >= 0 && j > i {
		precision = strings.TrimSpace(raw[i+1 : j])
	}
	return c + "(" + precision + ")", true
}

// DeclaredKind reports a BIGINT without a sign: one that is UNSIGNED or ZEROFILL, which
// implies it, or a SERIAL. It reports a BIT with a length, since the driver binds the bytes
// it reads from one as a string, whose number is that of its digits. And it reports a FLOAT,
// but not one with a precision that makes it a DOUBLE. JSON is a type of its own on MySQL
// alone.
func (d mysqlDialect) DeclaredKind(sqlType string) typedarg.Kind {
	name, rest := cutWord(sqlType)
	switch {
	case strings.EqualFold(name, "json") && !d.NoJSONType:
		return typedarg.JSON
	case strings.EqualFold(name, "serial"):
		return typedarg.Unsigned
	case strings.EqualFold(name, "bit") && strings.HasPrefix(rest, "("):
		return typedarg.Bits
	case strings.EqualFold(name, "float"), strings.EqualFold(name, "float4"):
		if digits, _, sized := strings.Cut(strings.TrimPrefix(rest, "("), ")"); sized && !strings.Contains(digits, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(digits)); err != nil || n > 24 {
				return typedarg.None
			}
		}
		return typedarg.Single
	case !strings.EqualFold(name, "bigint") && !strings.EqualFold(name, "int8"):
		return typedarg.None
	}
	if strings.HasPrefix(rest, "(") {
		_, rest, _ = strings.Cut(rest, ")")
	}
	for { // SIGNED may be written too, and means nothing beside one of the others
		switch name, rest = cutWord(rest); {
		case strings.EqualFold(name, "unsigned"), strings.EqualFold(name, "zerofill"):
			return typedarg.Unsigned
		case !strings.EqualFold(name, "signed"):
			return typedarg.None
		}
	}
}

// cutWord returns the word s starts with, up to a space or a parenthesis, and what follows.
func cutWord(s string) (word, rest string) {
	s = strings.TrimSpace(s)
	i := strings.IndexAny(s, " \t\n(")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

// mysqlTemporal is the set of canonical MySQL types with a fractional-seconds
// precision.
var mysqlTemporal = map[string]bool{"datetime": true, "timestamp": true, "time": true}

func (mssqlDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(mssqlTypeCanon, raw)
}

// ArgKind reports the columns whose values the driver binds as another type than
// the column's, given only their Go type: a time as DATETIMEOFFSET, and a string
// as NVARCHAR. DATETIMEOFFSET is among them because a time that is compared may
// go as a DATETIME2, and the types of bytes because a NULL goes as NVARCHAR, which
// the server converts to any type but these. The types of two-byte text are because
// the server takes bytes for the characters themselves.
func (mssqlDialect) ArgKind(sqlType string) typedarg.Kind {
	return mssqlArgKinds[typeName(sqlType)]
}

// mssqlArgKinds holds the SQL Server types ArgKind reports, by type name.
var mssqlArgKinds = map[string]typedarg.Kind{
	"datetime": typedarg.DateTime, "smalldatetime": typedarg.DateTime,
	"varchar": typedarg.VarChar, "char varying": typedarg.VarChar, "character varying": typedarg.VarChar,
	"char": typedarg.VarChar, "character": typedarg.VarChar,
	"text": typedarg.VarChar,
	"date": typedarg.Date, "time": typedarg.TimeOfDay, "datetimeoffset": typedarg.Instant,
	"binary": typedarg.Binary, "varbinary": typedarg.Binary, "binary varying": typedarg.Binary,
	"nvarchar": typedarg.NVarChar, "nchar": typedarg.NVarChar, "ntext": typedarg.NVarChar,
	"national character varying": typedarg.NVarChar, "national char varying": typedarg.NVarChar,
	"image": typedarg.Binary, "rowversion": typedarg.Binary, "timestamp": typedarg.Binary,
	"hierarchyid": typedarg.Binary, "geography": typedarg.Binary, "geometry": typedarg.Binary,
}

// canonicalColumnType looks raw up in m by its type name.
func canonicalColumnType(m map[string]string, raw string) (string, bool) {
	c, ok := m[typeName(raw)]
	return c, ok
}

// typeName returns the name of the column type raw: lower-cased, and without a
// size or precision suffix such as "(255)", "(10,2)" or "(max)".
func typeName(raw string) string {
	t := strings.ToLower(raw)
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = t[:i]
	}
	return strings.TrimSpace(t)
}

var (
	postgresTypeCanon = map[string]string{
		"bigint": "int8", "int8": "int8", "bigserial": "int8", "serial8": "int8",
		"integer": "int4", "int": "int4", "int4": "int4", "serial": "int4", "serial4": "int4",
		"smallint": "int2", "int2": "int2",
		"boolean": "bool", "bool": "bool",
		"double precision": "float8", "float8": "float8",
		"real": "float4", "float4": "float4",
		"numeric": "numeric", "decimal": "numeric",
		"text": "text", "character varying": "varchar", "varchar": "varchar", "char": "char", "character": "char",
		"bytea":                    "bytea",
		"timestamp with time zone": "timestamptz", "timestamptz": "timestamptz",
		"timestamp without time zone": "timestamp", "timestamp": "timestamp",
		"date": "date", "time": "time",
		"json": "json", "jsonb": "jsonb", "uuid": "uuid",
		"inet": "inet", "cidr": "cidr",
	}
	mysqlTypeCanon = map[string]string{
		"bigint": "bigint",
		"int":    "int", "integer": "int",
		"smallint": "smallint", "mediumint": "mediumint",
		"tinyint": "tinyint",
		"double":  "double", "double precision": "double", "real": "double",
		"float":   "float",
		"decimal": "decimal", "numeric": "decimal",
		"varchar": "varchar", "char": "char",
		"text": "text", "tinytext": "text", "mediumtext": "text", "longtext": "text",
		"blob": "blob", "tinyblob": "tinyblob", "mediumblob": "mediumblob", "longblob": "longblob",
		"varbinary": "varbinary",
		"datetime":  "datetime", "timestamp": "timestamp", "date": "date", "time": "time",
		"json": "json",
	}
	mssqlTypeCanon = map[string]string{
		"bigint":   "bigint",
		"int":      "int",
		"smallint": "smallint", "tinyint": "tinyint",
		"bit":   "bit",
		"float": "float", "real": "real",
		"decimal": "decimal", "numeric": "decimal",
		"nvarchar": "nvarchar", "varchar": "varchar", "nchar": "nchar", "char": "char",
		"varbinary": "varbinary", "binary": "binary",
		"datetime2": "datetime2", "datetime": "datetime", "date": "date", "time": "time",
		"uniqueidentifier": "uuid",
	}
	sqliteTypeCanon = map[string]string{
		"integer": "integer", "int": "integer",
		"text": "text",
		"real": "real", "double": "real", "float": "real",
		"blob":      "blob",
		"timestamp": "timestamp", "datetime": "timestamp",
		"numeric": "numeric",
	}
)
