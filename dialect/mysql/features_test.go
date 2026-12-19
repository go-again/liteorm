package mysql

import (
	"testing"

	"liteorm.org/dialect"
)

// Every dialect variant the server probe picks (MySQL, older MySQL, MariaDB)
// advertises the same DDL flags and capabilities, whatever it decides about
// functional indexes.
func TestProbedDialectDDLFeatures(t *testing.T) {
	want := dialect.FeatDropIndexOnTable | dialect.FeatAddColumnKeyword
	absent := dialect.FeatAlterUniqueConstraint | dialect.FeatAutoIncrementAfterPrimaryKey | dialect.FeatCaseInsensitiveTableNames
	for _, v := range []struct {
		hasExpression bool
		version       string
	}{{true, "8.0.36"}, {false, "5.7.44-log"}, {true, "11.4.2-MariaDB"}, {false, "10.11.6-MariaDB-0+deb12u1"}} {
		d := dialectFor(v.hasExpression, v.version)
		f := d.Features()
		if !f.Has(want) || f&absent != 0 {
			t.Errorf("dialectFor(%v, %q): DDL flags %b, want %b without %b", v.hasExpression, v.version, f&(want|absent), want, absent)
		}
		if _, ok := d.(dialect.Savepointer); ok {
			t.Errorf("dialectFor(%v, %q) implements Savepointer; MySQL uses the standard savepoint statements", v.hasExpression, v.version)
		}
		if _, ok := d.(dialect.ColumnTypeAlterer); !ok {
			t.Errorf("dialectFor(%v, %q) does not implement ColumnTypeAlterer", v.hasExpression, v.version)
		}
		if _, ok := d.(dialect.ColumnTypeCanonicalizer); !ok {
			t.Errorf("dialectFor(%v, %q) does not implement ColumnTypeCanonicalizer", v.hasExpression, v.version)
		}
	}
}
