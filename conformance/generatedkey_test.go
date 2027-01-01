package conformance_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"liteorm.org/gen"
)

// TestGeneratedModelKeys: a model that gen.FromDB makes of a table takes an integer key for the
// database's to number only where it does, and names the defaults of the columns.
func TestGeneratedModelKeys(t *testing.T) {
	type table struct {
		sql, def string // def is what the comment has of the key's default
		noAuto   bool
	}
	tables := map[string][]table{
		"sqlite": {
			{sql: "(id INTEGER PRIMARY KEY, n INT)"}, {sql: "(id INTEGER PRIMARY KEY AUTOINCREMENT, n INT)"}, {sql: "(id INTEGER, n INT, PRIMARY KEY (id))"},
			{sql: "(id BIGINT PRIMARY KEY, n INT)", noAuto: true}, {sql: "(id INTEGER PRIMARY KEY, n INT) WITHOUT ROWID", noAuto: true},
		},
		"postgres": {
			{sql: "(id BIGSERIAL PRIMARY KEY, n INT)"}, {sql: "(id INT GENERATED ALWAYS AS IDENTITY PRIMARY KEY, n INT)"}, {sql: "(id BIGINT PRIMARY KEY DEFAULT (random() * 1000000)::bigint, n INT)", def: "random()"},
			{sql: "(id BIGINT PRIMARY KEY, n INT)", noAuto: true}, {sql: "(id BIGINT PRIMARY KEY DEFAULT 0, n INT)", def: "0", noAuto: true}, {sql: "(id BIGINT PRIMARY KEY DEFAULT '-1'::bigint, n INT)", def: "'-1'::", noAuto: true},
		},
		"mysql": {
			{sql: "(id BIGINT AUTO_INCREMENT PRIMARY KEY, n INT)"}, {sql: "(id INT UNSIGNED AUTO_INCREMENT PRIMARY KEY, n INT)"},
			{sql: "(id BIGINT PRIMARY KEY, n INT)", noAuto: true}, {sql: "(id INT NOT NULL DEFAULT 0 PRIMARY KEY, n INT)", def: "0", noAuto: true},
		},
		"mssql": {
			{sql: "(id BIGINT IDENTITY PRIMARY KEY, n INT)"}, {sql: "(id BIGINT PRIMARY KEY DEFAULT (NEXT VALUE FOR gmk_ids), n INT)", def: "NEXT VALUE FOR"},
			{sql: "(id BIGINT PRIMARY KEY, n INT)", noAuto: true}, {sql: "(id INT PRIMARY KEY DEFAULT 0, n INT)", def: "((0))", noAuto: true},
		},
	}
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			cleanup := func() {
				dropTables(t, b.db, "gmk_rows")
				if b.db.Dialect().Name() == "mssql" {
					mustExec(t, b.db, "DROP SEQUENCE IF EXISTS gmk_ids")
				}
			}
			cleanup()
			t.Cleanup(cleanup)
			if b.db.Dialect().Name() == "mssql" {
				mustExec(t, b.db, "CREATE SEQUENCE gmk_ids START WITH 1")
			}
			for _, tb := range tables[b.db.Dialect().Name()] {
				dropTables(t, b.db, "gmk_rows")
				mustExec(t, b.db, "CREATE TABLE gmk_rows "+tb.sql)
				models, err := gen.FromDB(ctx, b.db, "gmk_rows")
				if err != nil {
					t.Fatal(err)
				}
				var src bytes.Buffer
				if err := gen.WriteModels(&src, "models", models...); err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(src.String(), "id,pk,noauto"); got != tb.noAuto {
					t.Errorf("%s: noauto %v, want %v:\n%s", tb.sql, got, tb.noAuto, src.String())
				}
				if _, def, _ := strings.Cut(src.String(), "//   - id: "); !strings.HasPrefix(strings.TrimLeft(strings.ToLower(def), "("), strings.TrimLeft(strings.ToLower(tb.def), "(")) || (def == "") != (tb.def == "") {
					t.Errorf("%s: the comment has no default %q:\n%s", tb.sql, tb.def, src.String())
				}
			}
		})
	}
}
