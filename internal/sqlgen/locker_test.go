package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

func TestTableLocker(t *testing.T) {
	want := map[string]map[dialect.LockMode]string{
		"postgres": {
			dialect.LockBlockWriters: `LOCK TABLE "schema_migrations" IN SHARE ROW EXCLUSIVE MODE`,
			dialect.LockBlockAll:     `LOCK TABLE "schema_migrations" IN ACCESS EXCLUSIVE MODE`,
		},
		"mssql": {
			dialect.LockBlockWriters: `SELECT TOP (1) 1 FROM [schema_migrations] WITH (TABLOCKX, HOLDLOCK)`,
			dialect.LockBlockAll:     `SELECT TOP (1) 1 FROM [schema_migrations] WITH (TABLOCKX, HOLDLOCK)`,
		},
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		l, ok := d.(dialect.TableLocker)
		modes, wantOK := want[d.Name()]
		if ok != wantOK {
			t.Errorf("%s: implements TableLocker = %v, want %v", d.Name(), ok, wantOK)
			continue
		}
		if !ok {
			continue
		}
		for mode, w := range modes {
			if got := l.LockTableSQL("schema_migrations", mode); got != w {
				t.Errorf("%s: LockTableSQL(mode %d) = %q, want %q", d.Name(), mode, got, w)
			}
		}
		// A lock that has to cover a DROP or a rename is only worth taking where
		// that DDL runs inside the transaction holding the lock.
		if !d.Features().Has(dialect.FeatTransactionalDDL) {
			t.Errorf("%s: a TableLocker dialect must have transactional DDL", d.Name())
		}
	}
}
