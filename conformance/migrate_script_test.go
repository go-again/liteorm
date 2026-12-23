package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// TestMigrateDialectScriptSyntax runs a migration written in each backend's own
// script syntax: MySQL '#' comments and executable comments, MariaDB's own
// executable comments (plain comments on MySQL), nested block
// comments, Postgres array subscripts next to a ']' in a string, and SQL Server
// GO batches holding a procedure body and a batch variable. Each statement must
// reach the server whole, so every row the step inserts is there.
func TestMigrateDialectScriptSyntax(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			f := b.db.Dialect().Features()
			drop := func() {
				if f.Has(dialect.FeatBatchSeparator) {
					execAll(t, b.db, "DROP PROCEDURE IF EXISTS script_proc")
				}
				execAll(t, b.db, "DROP TABLE IF EXISTS script_rows", "DROP TABLE IF EXISTS script_ledger")
			}
			drop()
			t.Cleanup(drop)

			up := "CREATE TABLE script_rows (id INT NOT NULL, note VARCHAR(50));\n" +
				"INSERT INTO script_rows (id, note) VALUES (1, 'plain'); -- trailing; comment\n" +
				"SELECT /*+ a hint or a comment */ COUNT(*) FROM script_rows;\n"
			want := []int64{1}
			if f.Has(dialect.FeatHashComment) {
				up += "# it's a note; not SQL\nINSERT INTO script_rows (id, note) VALUES (2, 'hash');\n"
				want = append(want, 2)
			}
			if f.Has(dialect.FeatExecutableComment) {
				up += "/*!40101 INSERT INTO script_rows (id, note) VALUES (3, 'exec') */;\n"
				want = append(want, 3)
				up += "/*M!100100 INSERT INTO script_rows (id, note) VALUES (8, 'mariadb') */;\n/*M! INSERT INTO script_rows (id, note) VALUES (9, 'any mariadb') */;\n" +
					"/*M!999999 INSERT INTO script_rows (id, note) VALUES (98, 'a later server') */;\n"
			}
			if f.Has(dialect.FeatMariaDBExecutableComment) {
				want = append(want, 8, 9)
			}
			if f.Has(dialect.FeatNestedComment) {
				up += "/* outer /* inner */ ; INSERT INTO script_rows (id, note) VALUES (99, 'x'); */\nINSERT INTO script_rows (id, note) VALUES (4, 'nested');\n"
				want = append(want, 4)
			}
			if f.Has(dialect.FeatArray) {
				up += "INSERT INTO script_rows (id, note) VALUES (5, (ARRAY['a]', 'b'])[1]);\n"
				want = append(want, 5)
			}
			if f.Has(dialect.FeatBatchSeparator) {
				up += "GO\nCREATE PROCEDURE script_proc AS\n  SET NOCOUNT ON;\n  INSERT INTO script_rows (id, note) VALUES (6, 'proc');\ngo\n" +
					"DECLARE @n int = 7;\nINSERT INTO script_rows (id, note) VALUES (@n, 'batch');\nGO\nEXEC script_proc\nGO\n"
				want = append(want, 6, 7)
			}

			m := migrate.New(b.db, migrate.WithTable("script_ledger"))
			if n, err := m.Up(ctx, []migrate.Migration{{Version: 1, Name: "syntax", Up: up}}); err != nil || n != 1 {
				t.Fatalf("Up = %d, %v; want 1 step\n%s", n, err, up)
			}
			type row struct {
				ID int64 `db:"id"`
			}
			rows, err := query.Raw[row](ctx, b.db, "SELECT id FROM script_rows ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, r := range rows {
				got = append(got, r.ID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("ids = %v, want %v", got, want)
			}
		})
	}
}

// TestMigrateBelowLedgerVersion: the ledger records one version, so a
// migration numbered below the applied version, added later, is never run and
// Status reports it Applied.
func TestMigrateBelowLedgerVersion(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	m := migrate.New(db)
	v1 := migrate.Migration{Version: 1, Name: "a", Up: "CREATE TABLE bl_a (id INTEGER)"}
	v2 := migrate.Migration{Version: 2, Name: "late", Up: "CREATE TABLE bl_late (id INTEGER)"}
	v3 := migrate.Migration{Version: 3, Name: "c", Up: "CREATE TABLE bl_c (id INTEGER)"}
	if n, err := m.Up(ctx, []migrate.Migration{v1, v3}); err != nil || n != 2 {
		t.Fatalf("Up = %d, %v; want 2", n, err)
	}
	if n, err := m.Up(ctx, []migrate.Migration{v1, v2, v3}); err != nil || n != 0 {
		t.Fatalf("Up with a migration below the ledger = %d, %v; want 0 run", n, err)
	}
	st, err := m.Status(ctx, []migrate.Migration{v1, v2, v3})
	if err != nil || !st[1].Applied {
		t.Fatalf("Status = %+v, %v; want version 2 reported as reached by the ledger", st, err)
	}
	if _, err := db.ExecContext(ctx, "SELECT 1 FROM bl_late"); err == nil {
		t.Fatal("bl_late exists; a migration below the ledger version must not run")
	}
}
