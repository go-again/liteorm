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

func TestLockTableSQL(t *testing.T) {
	cases := []struct {
		d    dialect.Dialect
		want string
	}{
		{SQLite, `DELETE FROM "items" WHERE 0`},
		{Postgres, `LOCK TABLE "items" IN ACCESS EXCLUSIVE MODE`},
		{MSSQL, `SELECT TOP (1) 1 FROM [items] WITH (TABLOCKX, HOLDLOCK)`},
	}
	for _, c := range cases {
		l, ok := c.d.(dialect.TableLocker)
		if !ok {
			t.Fatalf("%s: does not implement dialect.TableLocker", c.d.Name())
		}
		if got := l.LockTableSQL("items"); got != c.want {
			t.Errorf("%s: LockTableSQL = %s, want %s", c.d.Name(), got, c.want)
		}
		if !c.d.Features().Has(dialect.FeatTransactionalDDL) {
			t.Errorf("%s: a TableLocker dialect must have transactional DDL", c.d.Name())
		}
	}
	// MySQL commits implicitly on DDL, so a lock could not cover the rename.
	if _, ok := MySQL.(dialect.TableLocker); ok {
		t.Error("mysql must not implement dialect.TableLocker")
	}
}
