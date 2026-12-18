package migrate

import (
	"reflect"
	"testing"
	"testing/fstest"
)

func TestSplitStatements(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"two", "CREATE TABLE a (x int); CREATE TABLE b (y int);",
			[]string{"CREATE TABLE a (x int)", "CREATE TABLE b (y int)"}},
		{"line comment", "-- hi\nSELECT 1;\nSELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		{"semicolon in string", "INSERT INTO t VALUES ('a;b');", []string{"INSERT INTO t VALUES ('a;b')"}},
		{"escaped quote", "INSERT INTO t VALUES ('it''s; ok');", []string{"INSERT INTO t VALUES ('it''s; ok')"}},
		{"block comment", "/* drop; me */ SELECT 1;", []string{"SELECT 1"}},
		{"dollar quote", "CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql;",
			[]string{"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql"}},
		{"trailing no semicolon", "SELECT 1", []string{"SELECT 1"}},
		{"empty", "  \n -- nothing\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := splitStatements(c.in)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

func TestLoadFormats(t *testing.T) {
	fsys := fstest.MapFS{
		"001_init.up.sql":   {Data: []byte("CREATE TABLE a (x int);")},
		"001_init.down.sql": {Data: []byte("DROP TABLE a;")},
		"002_goose.sql":     {Data: []byte("-- +goose Up\nCREATE TABLE b (y int);\n-- +goose Down\nDROP TABLE b;")},
		"003_plain.sql":     {Data: []byte("CREATE TABLE c (z int);")},
		"readme.txt":        {Data: []byte("ignored")},
	}
	migs, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 3 {
		t.Fatalf("got %d migrations, want 3", len(migs))
	}
	if migs[0].Version != 1 || migs[1].Version != 2 || migs[2].Version != 3 {
		t.Errorf("versions = %d,%d,%d", migs[0].Version, migs[1].Version, migs[2].Version)
	}
	// split format: up + down
	if migs[0].Up != "CREATE TABLE a (x int);" || migs[0].Down != "DROP TABLE a;" {
		t.Errorf("v1 = up:%q down:%q", migs[0].Up, migs[0].Down)
	}
	// goose-annotated: sections extracted
	if want := "CREATE TABLE b (y int);"; trim(migs[1].Up) != want || trim(migs[1].Down) != "DROP TABLE b;" {
		t.Errorf("v2 goose = up:%q down:%q", migs[1].Up, migs[1].Down)
	}
	// plain: up-only
	if migs[2].Up != "CREATE TABLE c (z int);" || migs[2].Down != "" {
		t.Errorf("v3 plain = up:%q down:%q", migs[2].Up, migs[2].Down)
	}
}

func trim(s string) string {
	// goose sections keep surrounding newlines; normalize for the assertion.
	for len(s) > 0 && (s[0] == '\n' || s[0] == ' ') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}

func TestSplitStatementsBlocks(t *testing.T) {
	trigger := "CREATE TRIGGER t_ai AFTER INSERT ON t BEGIN\n" +
		"  INSERT INTO audit (a, kind) VALUES (NEW.a, CASE WHEN NEW.a > 0 THEN 'pos' ELSE 'neg' END);\n" +
		"  INSERT INTO audit (a, kind) VALUES (NEW.a, 'end;');\n" +
		"END"
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"trigger body kept whole", "CREATE TABLE t (a int);\n" + trigger + ";\nINSERT INTO t VALUES (1);",
			[]string{"CREATE TABLE t (a int)", trigger, "INSERT INTO t VALUES (1)"}},
		{"temp trigger, lower case", "create temp trigger x after delete on t begin delete from u; end; select 1;",
			[]string{"create temp trigger x after delete on t begin delete from u; end", "select 1"}},
		{"mysql procedure with END IF and nested block",
			"CREATE PROCEDURE p() BEGIN IF 1 THEN BEGIN SELECT 1; END; END IF; WHILE 0 DO SELECT 2; END WHILE; END; SELECT 3;",
			[]string{"CREATE PROCEDURE p() BEGIN IF 1 THEN BEGIN SELECT 1; END; END IF; WHILE 0 DO SELECT 2; END WHILE; END", "SELECT 3"}},
		{"case expression outside a block", "SELECT CASE WHEN 1 THEN 2 END; SELECT 3;",
			[]string{"SELECT CASE WHEN 1 THEN 2 END", "SELECT 3"}},
		{"transaction control still splits", "BEGIN; CREATE TABLE x (a int); END;",
			[]string{"BEGIN", "CREATE TABLE x (a int)", "END"}},
		{"identifier named like a keyword", "CREATE TABLE trigger_log (begin_at int, end_at int); SELECT 1;",
			[]string{"CREATE TABLE trigger_log (begin_at int, end_at int)", "SELECT 1"}},
		{"goose statement block", "-- +goose StatementBegin\nSELECT 1; SELECT 2;\n-- +goose StatementEnd\nSELECT 3;",
			[]string{"SELECT 1; SELECT 2", "SELECT 3"}},
		{"sql-migrate statement block, loose spelling", "SELECT 0;\n--+migrate   statementbegin\nSELECT 1; SELECT 2;\n-- +migrate StatementEnd\n",
			[]string{"SELECT 0", "SELECT 1; SELECT 2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := splitStatements(c.in); !reflect.DeepEqual(got, c.want) {
				t.Errorf("\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

func TestForeignKeysPragmaSet(t *testing.T) {
	for stmt, want := range map[string]bool{
		"PRAGMA foreign_keys=OFF":            true,
		"pragma FOREIGN_KEYS = 1":            true,
		"PRAGMA main.foreign_keys = 0":       true,
		"PRAGMA main . foreign_keys = 0":     true,
		`PRAGMA "foreign_keys"(off)`:         true,
		"PRAGMA foreign_keys":                false, // a read
		"PRAGMA main . foreign_keys":         false,
		"PRAGMA defer_foreign_keys = ON":     false,
		"PRAGMA foreign_key_check":           false,
		"SELECT 'PRAGMA foreign_keys = OFF'": false,
	} {
		if got := foreignKeysPragmaSet(stmt); got != want {
			t.Errorf("foreignKeysPragmaSet(%q) = %v, want %v", stmt, got, want)
		}
	}
}
