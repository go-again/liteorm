package sqlgen

import (
	"regexp"
	"strings"
)

// DeclaredTypesQuery, a method of every dialect, lists the columns of table with their types
// as a CREATE TABLE would declare them, with every length, precision and scale, which
// ColumnsQuery leaves out. The third column is 1 for a column that the database numbers: from a
// sequence, by the type SERIAL or as an identity, by AUTO_INCREMENT, or as the key of a table
// of SQLite that is its row id.
//
// SpellType, a method of every dialect, returns a type of DeclaredTypesQuery or of ColumnType
// in the one short spelling that both share, so that equal types have equal spellings. What
// the server's catalog then calls by another name, as Postgres does the SERIAL types, is left
// to the caller. A name in quotes stays as it is.

// DeclaredTypesQuery reads the text that CREATE TABLE gave each type, which is "" for none. A
// key that is the row id is the one that needs no index.
func (sqliteDialect) DeclaredTypesQuery(table string) string {
	return "SELECT name, type, pk > 0 AND NOT EXISTS (SELECT 1 FROM pragma_index_list(" + sqlLit(table) + ") WHERE origin = 'pk') AS generates FROM pragma_table_xinfo(" + sqlLit(table) + ") WHERE hidden <> 1"
}

func (sqliteDialect) SpellType(sqlType string) string {
	return strings.ToLower(strings.Join(strings.Fields(sqlType), " "))
}

// DeclaredTypesQuery reads the table an unqualified reference resolves to through the
// search_path, as ColumnsQuery does.
func (postgresDialect) DeclaredTypesQuery(table string) string {
	return `SELECT a.attname::text AS name, format_type(a.atttypid, a.atttypmod) AS type,
	CASE WHEN a.attidentity <> '' OR pg_get_expr(d.adbin, d.adrelid) LIKE 'nextval(%' THEN 1 ELSE 0 END AS generates
FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = to_regclass(quote_ident(` + pgLit(table) + `)) AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`
}

// pgLongTypes matches the names format_type gives the types that have a shorter one, with
// what follows the name.
var pgLongTypes = regexp.MustCompile(`^(character varying|character|bit varying|timestamp|time)(\(\d+\))?( with time zone| without time zone)?((?:\[\])*)$`)

func (postgresDialect) SpellType(sqlType string) string {
	if strings.Contains(sqlType, `"`) {
		return sqlType
	}
	s := strings.ToLower(sqlType)
	m := pgLongTypes.FindStringSubmatch(s)
	if m == nil {
		if strings.HasPrefix(s, "numeric(") {
			s = strings.Replace(s, ",0)", ")", 1) // a scale of 0 is the default
		}
		return s
	}
	name := m[1]
	switch name {
	case "character varying":
		name = "varchar"
	case "character":
		name = "char"
	case "bit varying":
		name = "varbit"
	}
	if m[3] == " with time zone" {
		name += "tz"
	}
	return name + m[2] + m[4]
}

func (mysqlDialect) DeclaredTypesQuery(table string) string {
	return `SELECT column_name AS name, column_type AS type, CASE WHEN extra LIKE '%auto_increment%' THEN 1 ELSE 0 END AS generates FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` ORDER BY ordinal_position`
}

// mysqlDisplayWidths are the display widths that MariaDB reports for an integer type declared
// without one, the unsigned form's second. The width of a TINYINT(1) is not among them: it
// stands for a boolean.
var mysqlDisplayWidths = map[string][2]string{
	"tinyint": {"(4)", "(3)"}, "smallint": {"(6)", "(5)"}, "mediumint": {"(9)", "(8)"}, "int": {"(11)", "(10)"}, "bigint": {"(20)", "(20)"},
}

func (mysqlDialect) SpellType(sqlType string) string {
	if strings.Contains(sqlType, "'") || strings.Contains(sqlType, "/*") { // the values of an ENUM or a SET, and an option of MariaDB's
		return sqlType
	}
	s := strings.ToLower(sqlType)
	name, rest, _ := strings.Cut(s, "(")
	width, flags, _ := strings.Cut(rest, ")")
	width = "(" + width + ")"
	switch w, ok := mysqlDisplayWidths[name]; {
	case s == "year(4)":
		return "year"
	case ok && (flags == "" && width == w[0] || flags == " unsigned" && width == w[1]):
		return name + flags
	case strings.HasSuffix(width, ",0)") && (name == "decimal" || name == "numeric"):
		return name + strings.TrimSuffix(width, ",0)") + ")" + flags // a scale of 0 is the default
	}
	return s
}

// DeclaredTypesQuery leaves out a precision or a scale that the type has without one. A type
// of the database's own has the name of its schema.
func (mssqlDialect) DeclaredTypesQuery(table string) string {
	chars := func(length string) string {
		return "ty.name + '(' + CASE c.max_length WHEN -1 THEN 'max' ELSE CAST(" + length + " AS varchar(5)) END + ')'"
	}
	return `SELECT c.name AS name, CASE
	WHEN ty.is_user_defined = 1 THEN QUOTENAME(SCHEMA_NAME(ty.schema_id)) + '.' + QUOTENAME(ty.name)
	WHEN ty.name IN ('varchar', 'char', 'varbinary', 'binary') THEN ` + chars("c.max_length") + `
	WHEN ty.name IN ('nvarchar', 'nchar') THEN ` + chars("c.max_length / 2") + `
	WHEN ty.name IN ('decimal', 'numeric') THEN ty.name + '(' + CAST(c.precision AS varchar(5)) + CASE c.scale WHEN 0 THEN '' ELSE ',' + CAST(c.scale AS varchar(5)) END + ')'
	WHEN ty.name IN ('datetime2', 'datetimeoffset', 'time') AND c.scale <> 7 THEN ty.name + '(' + CAST(c.scale AS varchar(5)) + ')'
	WHEN ty.name = 'vector' THEN 'vector(' + CAST((c.max_length - 8) / 4 AS varchar(5)) + ')'
	WHEN ty.name = 'timestamp' THEN 'rowversion'
	WHEN x.xml_collection_id IS NOT NULL THEN 'xml(' + CASE c.is_xml_document WHEN 1 THEN 'DOCUMENT ' ELSE '' END + QUOTENAME(SCHEMA_NAME(x.schema_id)) + '.' + QUOTENAME(x.name) + ')'
	ELSE ty.name END AS type, CASE WHEN c.is_identity = 1 THEN 1 ELSE 0 END AS generates
FROM sys.columns c
JOIN sys.types ty ON ty.user_type_id = c.user_type_id
LEFT JOIN sys.xml_schema_collections x ON x.xml_collection_id = c.xml_collection_id AND c.xml_collection_id <> 0
WHERE c.object_id = OBJECT_ID(` + mssqlObject(table) + `)
ORDER BY c.column_id`
}

func (mssqlDialect) SpellType(sqlType string) string {
	if strings.Contains(sqlType, "[") {
		return sqlType
	}
	return strings.ToLower(sqlType)
}
