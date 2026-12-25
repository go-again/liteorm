package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/query"
)

// TestExecWithoutStatement: SQL that holds no statement affects no rows, on the backends
// that accept it.
func TestExecWithoutStatement(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tx, err := b.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, sql := range []string{"", ";", " \n", "-- a comment", "/* a */ ;"} {
				for name, run := range map[string]func() (liteorm.Result, error){
					"ExecContext":     func() (liteorm.Result, error) { return b.db.ExecContext(ctx, sql) },
					"in a tx":         func() (liteorm.Result, error) { return tx.ExecContext(ctx, sql) },
					"ExecWithMarkers": func() (liteorm.Result, error) { return query.ExecWithMarkers(ctx, b.db, sql) },
				} {
					res, err := run()
					if err != nil {
						if b.id == conformance.BackendSQLite || b.id == conformance.BackendPostgres {
							t.Errorf("%s(%q): %v", name, sql, err)
						}
						continue // MySQL refuses an empty query
					}
					if n := res.RowsAffected(); n != 0 {
						t.Errorf("%s(%q) affected %d rows", name, sql, n)
					}
					if id, ok := res.(liteorm.LastInsertIder); ok && b.id == conformance.BackendSQLite {
						if n, err := id.LastInsertId(); n != 0 || err == nil {
							t.Errorf("%s(%q): LastInsertId = %d, %v; want an error", name, sql, n, err)
						}
					}
				}
			}
		})
	}
}
