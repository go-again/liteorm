package sqlgen_test

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// Every built-in dialect describes indexes by definition, so AutoMigrate
// matches live indexes by definition on all of them.
func TestDialectsDescribeIndexDefinitions(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes, sqlgen.MSSQL} {
		if _, ok := d.(dialect.IndexDefinitionIntrospector); !ok {
			t.Errorf("%s (%T) does not implement dialect.IndexDefinitionIntrospector", d.Name(), d)
		}
		if _, ok := d.(dialect.IndexIntrospector); !ok {
			t.Errorf("%s (%T) does not implement dialect.IndexIntrospector", d.Name(), d)
		}
	}
}

// The sqlgen.Postgres query resolves the table through the search_path, the way an
// unqualified table name in DDL does, not only in current_schema().
func TestPostgresIndexDefinitionsResolveTable(t *testing.T) {
	q := sqlgen.Postgres.(dialect.IndexDefinitionIntrospector).IndexDefinitionsQuery("Item's")
	if !strings.Contains(q, `ix.indrelid = to_regclass(quote_ident('Item''s'))`) {
		t.Errorf("query does not resolve the table with to_regclass:\n%s", q)
	}
	if strings.Contains(q, "current_schema()") {
		t.Errorf("query still filters on current_schema():\n%s", q)
	}
}

// The sqlgen.Postgres foreign-key-column query resolves the table exactly as
// the index-definition query does.
func TestPostgresForeignKeyColumnsResolveTable(t *testing.T) {
	q := sqlgen.Postgres.(dialect.IndexDefinitionIntrospector).ForeignKeyColumnsQuery("Item's")
	if !strings.Contains(q, `c.conrelid = to_regclass(quote_ident('Item''s'))`) {
		t.Errorf("query does not resolve the table with to_regclass:\n%s", q)
	}
	if strings.Contains(q, "current_schema()") {
		t.Errorf("query filters on current_schema():\n%s", q)
	}
}

// Every index-definition query ends its select list with the order of the key part:
// the nulls column, which only Postgres fills, and the descending column, which
// every dialect does; then the properties a model index never has.
func TestIndexDefinitionsKeyOrder(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes, sqlgen.MSSQL} {
		q := d.(dialect.IndexDefinitionIntrospector).IndexDefinitionsQuery("t")
		if !strings.Contains(q, " AS nulls,\n\t") || !strings.Contains(q, " AS descending,\n\t") {
			t.Errorf("%s: the select list does not have nulls and descending:\n%s", d.Name(), q)
		}
		rest := q[strings.Index(q, " AS descending"):]
		for _, col := range []string{" AS opts,", " AS kind,", " AS tail,", " AS lost,", " AS rules\nFROM "} {
			_, after, found := strings.Cut(rest, col)
			if !found {
				t.Errorf("%s: the select list does not end in opts, kind, tail, lost and rules, in that order:\n%s", d.Name(), q)
				break
			}
			rest = after
		}
		if strings.Contains(q, "NULL AS descending") {
			t.Errorf("%s: the direction of a key part is not read:\n%s", d.Name(), q)
		}
		if got := strings.Contains(q, "indoption"); got != d.Features().Has(dialect.FeatNullsSortHigh) {
			t.Errorf("%s: reads the key's NULL order = %v", d.Name(), got)
		}
	}
}

// sqlgen.MySQL reads STATISTICS.EXPRESSION only on a server that has it.
func TestMySQLIndexDefinitionsQueryVariants(t *testing.T) {
	modern := sqlgen.MySQL.(dialect.IndexDefinitionIntrospector).IndexDefinitionsQuery("t")
	if !strings.Contains(modern, "(expression, CHAR(92, 92 USING utf8mb4)") || !strings.Contains(modern, ") AS expr,") {
		t.Errorf("sqlgen.MySQL query should read EXPRESSION:\n%s", modern)
	}
	legacy := sqlgen.MySQLWithoutFunctionalIndexes.(dialect.IndexDefinitionIntrospector).IndexDefinitionsQuery("t")
	if strings.Contains(strings.ToLower(legacy), "expression") || !strings.Contains(legacy, "NULL AS expr") {
		t.Errorf("query for a server without functional indexes must not reference EXPRESSION:\n%s", legacy)
	}
	if !sqlgen.MySQL.Features().Has(dialect.FeatFunctionalIndex) || sqlgen.MySQLWithoutFunctionalIndexes.Features().Has(dialect.FeatFunctionalIndex) {
		t.Error("FeatFunctionalIndex must be set on sqlgen.MySQL and unset on the variant without functional indexes")
	}
	if sqlgen.MySQLWithoutFunctionalIndexes.Name() != "mysql" {
		t.Error("the variant must still be the mysql dialect")
	}
}

// Only a server that may restrict foreign keys to unique indexes is asked whether
// one blocks the table's changes; every dialect reports the column.
func TestReferencedIndexesBlocks(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes, sqlgen.MSSQL} {
		q := d.(dialect.ReferencedIndexIntrospector).ReferencedIndexesQuery("t")
		if !strings.Contains(q, " AS blocks\n") {
			t.Errorf("%s: no blocks column:\n%s", d.Name(), q)
		}
		if got := strings.Contains(q, "restrict_fk_on_non_standard_key"); got != (d == sqlgen.MySQL) {
			t.Errorf("%s: reads the server's restriction = %v", d.Name(), got)
		}
	}
}

// An index keeps a DESC column descending on every dialect but that of a MySQL-family
// server that ignores the word.
func TestDescendingIndexFeature(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes, sqlgen.MSSQL} {
		if !d.Features().Has(dialect.FeatDescendingIndex) {
			t.Errorf("%s: no FeatDescendingIndex", d.Name())
		}
	}
	if sqlgen.MySQLFor(sqlgen.MySQLServer{NoDescendingIndexes: true}).Features().Has(dialect.FeatDescendingIndex) {
		t.Error("a server that ignores DESC has FeatDescendingIndex")
	}
}
