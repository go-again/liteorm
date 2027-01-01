package sqlgen_test

import (
	"encoding/hex"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// tableQueries returns every introspection query d renders for table.
func tableQueries(d dialect.Dialect, table string) map[string]string {
	out := map[string]string{"ColumnsQuery": d.(dialect.Introspector).ColumnsQuery(table)}
	if c, ok := d.(dialect.IndexIntrospector); ok {
		out["IndexesQuery"] = c.IndexesQuery(table)
	}
	if c, ok := d.(dialect.ColumnIntrospector); ok {
		out["ColumnsFullQuery"] = c.ColumnsFullQuery(table)
	}
	if c, ok := d.(dialect.IndexDefinitionIntrospector); ok {
		out["IndexDefinitionsQuery"] = c.IndexDefinitionsQuery(table)
		out["ForeignKeyColumnsQuery"] = c.ForeignKeyColumnsQuery(table)
	}
	if c, ok := d.(dialect.ReferencedIndexIntrospector); ok {
		out["ReferencedIndexesQuery"] = c.ReferencedIndexesQuery(table)
	}
	out["DeclaredTypesQuery"] = d.(typeDescriber).DeclaredTypesQuery(table)
	return out
}

// TestMySQLIntrospectionLiteralReadsInEveryMode: a table name holding a
// backslash is a hexadecimal literal, which reads the same whether or not
// sql_mode has NO_BACKSLASH_ESCAPES; any other name is a plain literal with its
// quotes doubled.
func TestMySQLIntrospectionLiteralReadsInEveryMode(t *testing.T) {
	plain := sqlgen.MySQLFor(sqlgen.MySQLServer{NoBackslashEscapes: true})
	for _, d := range []dialect.Dialect{sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes, plain} {
		for name, q := range tableQueries(d, `t\' OR 1=1 -- \`) {
			if strings.Contains(q, "OR 1=1") || !strings.Contains(q, "_utf8mb4 0x"+hex.EncodeToString([]byte(`t\' OR 1=1 -- \`))) {
				t.Errorf("%s: table not a hexadecimal literal:\n%s", name, q)
			}
		}
		for name, q := range tableQueries(d, "it's") {
			if !strings.Contains(q, "'it''s'") || strings.Contains(q, "_utf8mb4 0x") {
				t.Errorf("%s: want the table as a plain literal:\n%s", name, q)
			}
		}
	}
}

// TestPostgresIntrospectionLiteralEscapesBackslash: a table name holding a
// backslash is an escape string, which reads the same whatever
// standard_conforming_strings says; any other name stays a plain literal.
func TestPostgresIntrospectionLiteralEscapesBackslash(t *testing.T) {
	for name, q := range tableQueries(sqlgen.Postgres, `t\' OR 1=1 -- \`) {
		if n := strings.Count(q, "OR 1=1"); n == 0 || strings.Count(q, `E't\\'' OR 1=1 -- \\'`) != n {
			t.Errorf("%s: table literal not escaped:\n%s", name, q)
		}
	}
	for name, q := range tableQueries(sqlgen.Postgres, "it's") {
		if !strings.Contains(q, "'it''s'") || strings.Contains(q, "E'it") {
			t.Errorf("%s: want the table as a plain literal:\n%s", name, q)
		}
	}
}

// TestStringLiteral: only a string the standard '…' can't hold on a dialect is
// written another way.
func TestStringLiteral(t *testing.T) {
	dialects := []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL}
	for _, c := range []struct {
		in   string
		want [4]string // in the order of dialects
	}{
		{"", [4]string{`''`, `''`, `''`, `''`}},
		{"it's", [4]string{`'it''s'`, `'it''s'`, `'it''s'`, `'it''s'`}},
		{"größe", [4]string{`'größe'`, `'größe'`, `'größe'`, `N'größe'`}},
		{`a\`, [4]string{`'a\'`, `E'a\\'`, `_utf8mb4 0x615c`, `'a\'`}},
		{`\'`, [4]string{`'\'''`, `E'\\'''`, `_utf8mb4 0x5c27`, `'\'''`}},
	} {
		for i, d := range dialects {
			if got := sqlgen.StringLiteral(d, c.in); got != c.want[i] {
				t.Errorf("%s: StringLiteral(%q) = %s, want %s", d.Name(), c.in, got, c.want[i])
			}
		}
	}
}

// TestMSSQLIntrospectionQuotesObjectName: every SQL Server lookup of the table
// by OBJECT_ID brackets the name with QUOTENAME, so a dot in it is not read as
// a schema separator.
func TestMSSQLIntrospectionQuotesObjectName(t *testing.T) {
	for name, q := range tableQueries(sqlgen.MSSQL, "v1.items") {
		n := strings.Count(q, "OBJECT_ID(")
		if n == 0 || strings.Count(q, "OBJECT_ID(QUOTENAME(N'v1.items'))") != n {
			t.Errorf("%s: OBJECT_ID without QUOTENAME:\n%s", name, q)
		}
	}
}
