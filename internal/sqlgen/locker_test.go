package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

func TestTableLocker(t *testing.T) {
	want := map[string]string{
		"postgres": `LOCK TABLE "schema_migrations" IN SHARE ROW EXCLUSIVE MODE`,
		"mssql":    `SELECT TOP (1) 1 FROM [schema_migrations] WITH (TABLOCKX, HOLDLOCK)`,
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		l, ok := d.(dialect.TableLocker)
		w, wantOK := want[d.Name()]
		if ok != wantOK {
			t.Errorf("%s: implements TableLocker = %v, want %v", d.Name(), ok, wantOK)
			continue
		}
		if ok && l.LockTableSQL("schema_migrations") != w {
			t.Errorf("%s: LockTableSQL = %q, want %q", d.Name(), l.LockTableSQL("schema_migrations"), w)
		}
	}
}
