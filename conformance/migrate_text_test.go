package conformance_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"liteorm.org/conformance"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

type scriptRow struct {
	N int64  `db:"n"`
	V string `db:"v"`
}

// TestMigrateScriptText: the statements of a file reach the server as they are written,
// whatever their strings, comments and bodies hold.
func TestMigrateScriptText(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			pg, my, ms, lite := b.id == conformance.BackendPostgres, b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB, b.id == conformance.BackendMSSQL, b.id == conformance.BackendSQLite
			base := "CREATE TABLE script_t (n BIGINT NOT NULL, v VARCHAR(200));\n"
			type tc struct {
				name, up string
				want     []string // v in order of n
				skip     bool
			}
			cases := []tc{
				{"semicolon in string", base + "INSERT INTO script_t VALUES (1, 'a;b'); INSERT INTO script_t VALUES (2, 'c')", []string{"a;b", "c"}, false},
				{"comment in string", base + "INSERT INTO script_t VALUES (1, 'a--b'); INSERT INTO script_t VALUES (2, '/* x'); INSERT INTO script_t VALUES (3, '*/')", []string{"a--b", "/* x", "*/"}, false},
				{"comments", "-- first; one\n/* a ; b\n -- ' */" + base + "INSERT INTO script_t VALUES (1, 'a') -- it's; so\n; -- don't\nINSERT INTO script_t /* it's; */ VALUES (2, 'b');\n-- end's", []string{"a", "b"}, false},
				{"doubled quotes", base + "INSERT INTO script_t VALUES (1, 'it''s; ok'); INSERT INTO script_t VALUES (2, ''''); INSERT INTO script_t VALUES (3, ''';''')", []string{"it's; ok", "'", "';'"}, false},
				{"crlf", strings.ReplaceAll(base+"-- a comment\nINSERT INTO script_t VALUES (1, 'a');\nINSERT INTO script_t VALUES (2, 'b');\n", "\n", "\r\n"), []string{"a", "b"}, false},
				{"line break in string", base + "INSERT INTO script_t VALUES (1, 'a\nb\n\nc')", []string{"a\nb\n\nc"}, false},
				{"cr in string", base + "INSERT INTO script_t VALUES (1, 'a\r\nb')", []string{"a\r\nb"}, false},
				{"go in string", base + "INSERT INTO script_t VALUES (1, 'a\nGO\nb')", []string{"a\nGO\nb"}, false},
				{"bom", "\ufeff" + base + "INSERT INTO script_t VALUES (1, 'a')", []string{"a"}, false},
				{"bom goose", "\ufeff-- +goose Up\n" + base + "INSERT INTO script_t VALUES (1, 'a');\n-- +goose Down\nDROP TABLE script_t;", []string{"a"}, false},
				{"bom comment", "\ufeff-- it's a comment\n" + base + "INSERT INTO script_t VALUES (1, 'a');", []string{"a"}, false},
				{"empty statements", ";;\n" + base + ";\n;INSERT INTO script_t VALUES (1, 'a');;", []string{"a"}, false},
				{"percent and question", base + "INSERT INTO script_t VALUES (1, 'a?b%sc$1:x@p1');", []string{"a?b%sc$1:x@p1"}, false},
				{"unicode", base + "INSERT INTO script_t VALUES (1, " + map[bool]string{true: "N", false: ""}[ms] + "'żółć 日本');", []string{"żółć 日本"}, ms},
				{"dollar", base + "INSERT INTO script_t VALUES (1, $$a;'b$$); INSERT INTO script_t VALUES (2, $x$c;$$d$x$);", []string{"a;'b", "c;$$d"}, !pg},
				{"dollar function", base + "CREATE OR REPLACE FUNCTION script_f() RETURNS text AS $body$\nBEGIN\n  -- it's; here\n  RETURN 'x;y';\nEND;\n$body$ LANGUAGE plpgsql;\nINSERT INTO script_t SELECT 1, script_f();", []string{"x;y"}, !pg},
				{"sql function", base + "CREATE OR REPLACE FUNCTION script_g(a int) RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT a + 1; SELECT a + 2; END;\nINSERT INTO script_t SELECT 1, script_g(1)::text;", []string{"3"}, !pg},
				{"do block", base + "DO $$ BEGIN INSERT INTO script_t VALUES (1, 'a;'); IF true THEN INSERT INTO script_t VALUES (2, 'b'); END IF; END $$;", []string{"a;", "b"}, !pg},
				{"escape string", base + "INSERT INTO script_t VALUES (1, E'a\\';b'); INSERT INTO script_t VALUES (2, e'c\\\\');", []string{"a';b", "c\\"}, !pg},
				{"backslash at end", base + "INSERT INTO script_t VALUES (1, 'a\\'); INSERT INTO script_t VALUES (2, 'b');", []string{"a\\", "b"}, my},
				{"mysql backslash", base + "INSERT INTO script_t VALUES (1, 'a\\\\'); INSERT INTO script_t VALUES (2, 'b\\';c'); INSERT INTO script_t VALUES (3, \"d\\\";e\");", []string{"a\\", "b';c", "d\";e"}, !my},
				{"mysql hash", "# it's; a comment\n" + base + "INSERT INTO script_t VALUES (1, 'a#b'); # so;\n", []string{"a#b"}, !my},
				{"mysql minus", base + "INSERT INTO script_t VALUES (1, 5--1); INSERT INTO script_t VALUES (2, 'b'); UPDATE script_t SET v = n--1 WHERE n = 1;", []string{"2", "b"}, !my},
				{"mysql procedure", base + "DROP PROCEDURE IF EXISTS script_p;\nCREATE PROCEDURE script_p() BEGIN DECLARE i INT DEFAULT 1; WHILE i < 3 DO INSERT INTO script_t VALUES (i, 'a;'); SET i = i + 1; END WHILE; IF i = 3 THEN INSERT INTO script_t VALUES (3, CASE WHEN i > 1 THEN 'x' ELSE 'y' END); END IF; END;\nCALL script_p();", []string{"a;", "a;", "x"}, !my},
				{"go batches", base + "GO\nINSERT INTO script_t VALUES (1, 'a');\ngo\n  GO  \nCREATE OR ALTER PROCEDURE script_p AS\nINSERT INTO script_t VALUES (2, 'b;');\nINSERT INTO script_t VALUES (3, 'c');\nGO\nEXEC script_p", []string{"a", "b;", "c"}, !ms},
				{"brackets", "CREATE TABLE script_t (n BIGINT NOT NULL, v VARCHAR(200), [a;'b] INT);\nINSERT INTO script_t VALUES (1, 'a', 1); INSERT INTO script_t VALUES (2, 'b', 1)", []string{"a", "b"}, !ms && !lite},
				{"nested comment", "/* a /* b; */ ' ; */" + base + "INSERT INTO script_t VALUES (1, 'a');", []string{"a"}, !ms && !pg},
				{"trigger", base + "CREATE TRIGGER script_tr AFTER INSERT ON script_t WHEN new.n = 1 BEGIN INSERT INTO script_t VALUES (2, 'x;'); UPDATE script_t SET v = CASE WHEN n = 1 THEN 'one' ELSE v END; END;\nINSERT INTO script_t VALUES (1, 'a');", []string{"one", "x;"}, !lite},
				{"quoted names", map[bool]string{true: "CREATE TABLE script_t (n BIGINT NOT NULL, v VARCHAR(200), `a;'\"b` INT);", false: "CREATE TABLE script_t (n BIGINT NOT NULL, v VARCHAR(200), \"a;'`b\" INT);"}[my] + "INSERT INTO script_t VALUES (1, 'a', 1); INSERT INTO script_t VALUES (2, 'b', 1)", []string{"a", "b"}, false},
			}
			clean := func() {
				dropTables(t, b.db, "script_t", "script_mig")
				if my || ms {
					_, _ = b.db.ExecContext(ctx, "DROP PROCEDURE IF EXISTS script_p")
				}
			}
			defer clean()
			for _, c := range cases {
				if c.skip {
					continue
				}
				clean()
				migs, err := migrate.Load(fstest.MapFS{"001_text.sql": {Data: []byte(c.up)}})
				if err != nil {
					t.Errorf("%s: Load: %v", c.name, err)
					continue
				}
				if _, err := migrate.New(b.db, migrate.WithTable("script_mig")).Up(ctx, migs); err != nil {
					t.Errorf("%s: Up: %v", c.name, err)
					continue
				}
				rows, err := query.Raw[scriptRow](ctx, b.db, "SELECT n, v FROM script_t ORDER BY n")
				var got []string
				for _, r := range rows {
					got = append(got, r.V)
				}
				if err != nil || fmt.Sprintf("%q", got) != fmt.Sprintf("%q", c.want) {
					t.Errorf("%s: got %q, want %q, %v", c.name, got, c.want, err)
				}
			}
		})
	}
}
