package sqlgen

import (
	"reflect"
	"testing"

	"liteorm.org/dialect"
)

// TestSchemaRules: the rules of each dialect, every one of them.
func TestSchemaRules(t *testing.T) {
	dialects := map[string]dialect.Dialect{
		"sqlite": SQLite, "postgres": Postgres, "mysql": MySQL, "mssql": MSSQL,
		"mariadb": MySQLFor(MySQLServer{NoFunctionalIndexes: true, NoForShare: true, NoJSONType: true, MariaDBComments: true}),
	}
	want := map[string][]string{ // the dialects that have the rule
		"CreateTableIfNotExists":       {"sqlite", "postgres", "mysql", "mariadb"},
		"AddColumnKeyword":             {"sqlite", "postgres", "mysql", "mariadb"},
		"AutoIncrementAfterPrimaryKey": {"sqlite"},
		"NullablePrimaryKey":           {"sqlite"},
		"CaseInsensitiveTableNames":    {"sqlite", "mssql"},
		"DropIndexOnTable":             {"mysql", "mariadb", "mssql"},
		"AlterTableIndexes":            {"mysql", "mariadb"},
		"AlterUniqueConstraint":        {"postgres", "mssql"},
		"IndexPrefixLength":            {"mysql", "mariadb"},
		"ForeignKeyRestrict":           {"sqlite", "postgres", "mysql", "mariadb"},
		"ForeignKeySetDefault":         {"sqlite", "postgres", "mssql"},
		"FoldsUnquotedIdentifiers":     {"postgres"},
		"EscapeString":                 {"postgres"},
	}
	rules := reflect.TypeFor[dialect.SchemaRules]()
	if rules.NumField() != len(want) {
		t.Errorf("SchemaRules has %d rules, the test %d", rules.NumField(), len(want))
	}
	for name, d := range dialects {
		got := reflect.ValueOf(SchemaRules(d))
		for i := range rules.NumField() {
			rule, has := rules.Field(i).Name, false
			for _, w := range want[rule] {
				has = has || w == name
			}
			if got.Field(i).Bool() != has {
				t.Errorf("%s: %s = %v, want %v", name, rule, got.Field(i).Bool(), has)
			}
		}
	}
	if got := SchemaRules(struct{ dialect.Dialect }{SQLite}); got != (dialect.SchemaRules{}) {
		t.Errorf("a dialect that states no rules has %+v", got)
	}
}
