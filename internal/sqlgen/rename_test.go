package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

func TestRenameTableSQL(t *testing.T) {
	cases := []struct {
		d    dialect.Dialect
		want string
	}{
		{SQLite, `ALTER TABLE "old_items" RENAME TO "items"`},
		{Postgres, `ALTER TABLE "old_items" RENAME TO "items"`},
		{MySQL, "ALTER TABLE `old_items` RENAME TO `items`"},
		{MSSQL, `EXEC sp_rename N'[old_items]', N'items'`},
	}
	for _, c := range cases {
		r, ok := c.d.(dialect.TableRenamer)
		if !ok {
			t.Fatalf("%s: does not implement dialect.TableRenamer", c.d.Name())
		}
		if got := r.RenameTableSQL("old_items", "items"); got != c.want {
			t.Errorf("%s: RenameTableSQL = %s, want %s", c.d.Name(), got, c.want)
		}
	}
	// Identifiers are escaped, not interpolated: an embedded quote is doubled, and
	// SQL Server's string-literal arguments double a single quote.
	if got, want := MSSQL.(dialect.TableRenamer).RenameTableSQL("a]'b", "c'd"), `EXEC sp_rename N'[a]]''b]', N'c''d'`; got != want {
		t.Errorf("mssql escaping: got %s, want %s", got, want)
	}
	if got, want := SQLite.(dialect.TableRenamer).RenameTableSQL(`a"b`, "c"), `ALTER TABLE "a""b" RENAME TO "c"`; got != want {
		t.Errorf("sqlite escaping: got %s, want %s", got, want)
	}
}

// TestLockDatabaseSQL: only SQLite, whose write lock covers the database, takes
// it with a statement naming no table (so no trigger or foreign key action runs).
func TestLockDatabaseSQL(t *testing.T) {
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		l, ok := d.(dialect.DatabaseLocker)
		if ok != (d.Name() == "sqlite") {
			t.Errorf("%s: implements DatabaseLocker = %v", d.Name(), ok)
			continue
		}
		if ok && l.LockDatabaseSQL() != "PRAGMA main.incremental_vacuum(1)" {
			t.Errorf("%s: LockDatabaseSQL = %q", d.Name(), l.LockDatabaseSQL())
		}
	}
}

// TestSchemaTablesQuery: SQL Server's TablesQuery keeps listing every schema
// (table browsers rely on it); only the separate SchemaTablesQuery is scoped to
// the login's default schema.
func TestSchemaTablesQuery(t *testing.T) {
	if got, want := MSSQL.(dialect.TableLister).TablesQuery(), "SELECT name FROM sys.tables ORDER BY name"; got != want {
		t.Errorf("mssql TablesQuery = %q, want %q", got, want)
	}
	if got, want := MSSQL.(dialect.SchemaTableLister).SchemaTablesQuery(), "SELECT name FROM sys.tables WHERE schema_id = SCHEMA_ID() ORDER BY name"; got != want {
		t.Errorf("mssql SchemaTablesQuery = %q, want %q", got, want)
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL} {
		if _, ok := d.(dialect.SchemaTableLister); ok {
			t.Errorf("%s: TablesQuery is already scoped to the connected schema; SchemaTableLister is not needed", d.Name())
		}
	}
}
