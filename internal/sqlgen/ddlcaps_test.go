package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// The DDL feature flags and capabilities each built-in dialect advertises. The
// MySQL variant without functional indexes (MariaDB, older MySQL) differs from
// MySQL only in dialect.FeatFunctionalIndex.
func TestDDLFeatureFlags(t *testing.T) {
	dialects := []struct {
		name string
		d    dialect.Dialect
	}{
		{"sqlite", SQLite}, {"postgres", Postgres}, {"mysql", MySQL},
		{"mysql-without-functional-indexes", MySQLWithoutFunctionalIndexes}, {"mssql", MSSQL},
	}
	flags := []struct {
		name string
		f    dialect.Feature
		want map[string]bool
	}{
		{"FeatDropIndexOnTable", dialect.FeatDropIndexOnTable,
			map[string]bool{"mysql": true, "mysql-without-functional-indexes": true, "mssql": true}},
		{"FeatAlterUniqueConstraint", dialect.FeatAlterUniqueConstraint,
			map[string]bool{"postgres": true, "mssql": true}},
		{"FeatAddColumnKeyword", dialect.FeatAddColumnKeyword,
			map[string]bool{"sqlite": true, "postgres": true, "mysql": true, "mysql-without-functional-indexes": true}},
		{"FeatAutoIncrementAfterPrimaryKey", dialect.FeatAutoIncrementAfterPrimaryKey,
			map[string]bool{"sqlite": true}},
		{"FeatCaseInsensitiveTableNames", dialect.FeatCaseInsensitiveTableNames,
			map[string]bool{"sqlite": true, "mssql": true}},
		{"FeatSnapshotIsolation", dialect.FeatSnapshotIsolation,
			map[string]bool{"mssql": true}},
		{"FeatFullJoin", dialect.FeatFullJoin,
			map[string]bool{"sqlite": true, "postgres": true, "mssql": true}},
		{"FeatInsertDefaultValues", dialect.FeatInsertDefaultValues,
			map[string]bool{"sqlite": true, "postgres": true, "mssql": true}},
		{"FeatOffsetRequiresLimit", dialect.FeatOffsetRequiresLimit,
			map[string]bool{"sqlite": true, "mysql": true, "mysql-without-functional-indexes": true}},
	}
	for _, fl := range flags {
		for _, dd := range dialects {
			if got := dd.d.Features().Has(fl.f); got != fl.want[dd.name] {
				t.Errorf("%s advertises %s = %v, want %v", dd.name, fl.name, got, fl.want[dd.name])
			}
		}
	}
	caps := []struct {
		name string
		has  func(dialect.Dialect) bool
		want map[string]bool
	}{
		{"Savepointer", func(d dialect.Dialect) bool { _, ok := d.(dialect.Savepointer); return ok },
			map[string]bool{"mssql": true}},
		{"ColumnTypeAlterer", func(d dialect.Dialect) bool { _, ok := d.(dialect.ColumnTypeAlterer); return ok },
			map[string]bool{"postgres": true, "mysql": true, "mysql-without-functional-indexes": true, "mssql": true}},
		{"ReferencedIndexIntrospector", func(d dialect.Dialect) bool { _, ok := d.(dialect.ReferencedIndexIntrospector); return ok },
			map[string]bool{"sqlite": true, "postgres": true, "mysql": true, "mysql-without-functional-indexes": true, "mssql": true}},
		{"StringLiteralQuoter", func(d dialect.Dialect) bool { _, ok := d.(dialect.StringLiteralQuoter); return ok },
			map[string]bool{"postgres": true, "mysql": true, "mysql-without-functional-indexes": true, "mssql": true}},
		{"ColumnTypeCanonicalizer", func(d dialect.Dialect) bool { _, ok := d.(dialect.ColumnTypeCanonicalizer); return ok },
			map[string]bool{"sqlite": true, "postgres": true, "mysql": true, "mysql-without-functional-indexes": true, "mssql": true}},
	}
	for _, c := range caps {
		for _, dd := range dialects {
			if got := c.has(dd.d); got != c.want[dd.name] {
				t.Errorf("%s implements %s = %v, want %v", dd.name, c.name, got, c.want[dd.name])
			}
		}
	}
}

func TestSavepointerSQL(t *testing.T) {
	s := MSSQL.(dialect.Savepointer)
	if got := s.SavepointSQL("sp_1"); got != "SAVE TRANSACTION sp_1" {
		t.Errorf("SavepointSQL = %q", got)
	}
	if got := s.RollbackToSavepointSQL("sp_1"); got != "ROLLBACK TRANSACTION sp_1" {
		t.Errorf("RollbackToSavepointSQL = %q", got)
	}
	if got := s.ReleaseSavepointSQL("sp_1"); got != "" {
		t.Errorf("ReleaseSavepointSQL = %q, want none", got)
	}
}

func TestAlterColumnTypeSQL(t *testing.T) {
	want := map[dialect.Dialect]string{
		Postgres: `ALTER TABLE "t" ALTER COLUMN "c" TYPE TEXT`,
		MySQL:    "ALTER TABLE `t` MODIFY COLUMN `c` TEXT",
		MSSQL:    "ALTER TABLE [t] ALTER COLUMN [c] TEXT",
	}
	for d, w := range want {
		if got := d.(dialect.ColumnTypeAlterer).AlterColumnTypeSQL("t", "c", "TEXT"); got != w {
			t.Errorf("%s: AlterColumnTypeSQL = %q, want %q", d.Name(), got, w)
		}
	}
}

// Every type a dialect's ColumnType renders is one its canonicalizer knows, so
// schema diffing can compare it with the catalog's spelling.
func TestCanonicalColumnTypeKnowsRenderedTypes(t *testing.T) {
	goTypes := []string{"int64", "int", "int32", "int16", "int8", "uint8", "bool", "float64", "float32", "string", "[]byte", "time.Time"}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		c := d.(dialect.ColumnTypeCanonicalizer)
		for _, gt := range goTypes {
			for _, auto := range []bool{false, true} {
				f := &dialect.Field{Name: "c", GoType: gt, PrimaryKey: auto, AutoIncrement: auto}
				typ := d.ColumnType(f)
				if _, ok := c.CanonicalColumnType(typ); !ok {
					t.Errorf("%s: CanonicalColumnType(%q) (for %s) unknown", d.Name(), typ, gt)
				}
			}
		}
	}
}
