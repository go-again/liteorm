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
