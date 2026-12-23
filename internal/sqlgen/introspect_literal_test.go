package sqlgen_test

import (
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
	return out
}

// TestMySQLIntrospectionLiteralEscapesBackslash: MySQL reads a backslash in a
// string literal as an escape, so a table name's backslashes are doubled along
// with its quotes and the literal can't end early.
func TestMySQLIntrospectionLiteralEscapesBackslash(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes} {
		for name, q := range tableQueries(d, `t\' OR 1=1 -- \`) {
			if !strings.Contains(q, `'t\\'' OR 1=1 -- \\'`) {
				t.Errorf("%s: table literal not escaped:\n%s", name, q)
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
