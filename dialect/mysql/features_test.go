package mysql

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// Every dialect the server probes pick (MySQL, older MySQL, MariaDB) advertises the
// same schema rules and capabilities, whatever they answer.
func TestProbedDialectDDLFeatures(t *testing.T) {
	want := sqlgen.SchemaRules(sqlgen.MySQL)
	for name, p := range servers {
		d, err := probeDialect(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := sqlgen.SchemaRules(d); got != want {
			t.Errorf("%s: schema rules %+v, want %+v", name, got, want)
		}
		if _, ok := d.(dialect.Savepointer); ok {
			t.Errorf("%s: implements Savepointer; MySQL uses the standard savepoint statements", name)
		}
		if _, ok := d.(dialect.ColumnTypeAlterer); !ok {
			t.Errorf("%s: does not implement ColumnTypeAlterer", name)
		}
		if _, ok := d.(dialect.ColumnTypeCanonicalizer); !ok {
			t.Errorf("%s: does not implement ColumnTypeCanonicalizer", name)
		}
	}
}
