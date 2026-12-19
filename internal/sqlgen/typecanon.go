package sqlgen

import "strings"

// Column type canonicalization (dialect.ColumnTypeCanonicalizer). Each map folds
// every spelling the dialect's ColumnType renders and every spelling its catalog
// reports for the same type onto one token.

func (sqliteDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(sqliteTypeCanon, raw)
}
func (postgresDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(postgresTypeCanon, raw)
}
func (mysqlDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(mysqlTypeCanon, raw)
}
func (mssqlDialect) CanonicalColumnType(raw string) (string, bool) {
	return canonicalColumnType(mssqlTypeCanon, raw)
}

// canonicalColumnType looks raw up in m after lower-casing it and dropping a
// size or precision suffix such as "(255)", "(10,2)" or "(max)".
func canonicalColumnType(m map[string]string, raw string) (string, bool) {
	t := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	c, ok := m[t]
	return c, ok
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
		"blob": "blob", "tinyblob": "blob", "mediumblob": "blob", "longblob": "blob",
		"datetime": "datetime", "timestamp": "timestamp", "date": "date", "time": "time",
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
