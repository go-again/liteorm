package mysql

import (
	"testing"

	"liteorm.org/dialect"
)

// Every dialect the server probes pick (MySQL, older MySQL, MariaDB) advertises the
// same DDL flags and capabilities, whatever they answer.
func TestProbedDialectDDLFeatures(t *testing.T) {
	want := dialect.FeatDropIndexOnTable | dialect.FeatAddColumnKeyword
	absent := dialect.FeatAlterUniqueConstraint | dialect.FeatAutoIncrementAfterPrimaryKey | dialect.FeatCaseInsensitiveTableNames
	for name, p := range servers {
		d, err := probeDialect(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		f := d.Features()
		if !f.Has(want) || f&absent != 0 {
			t.Errorf("%s: DDL flags %b, want %b without %b", name, f&(want|absent), want, absent)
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
