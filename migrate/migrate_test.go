package migrate

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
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
			got := splitStatements(c.in, syntax{})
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
			if got := splitStatements(c.in, syntax{}); !reflect.DeepEqual(got, c.want) {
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
		if got := foreignKeysPragmaSet(words(stmt)); got != want {
			t.Errorf("foreignKeysPragmaSet(%q) = %v, want %v", stmt, got, want)
		}
	}
}

// TestSplitStatementsBlockDepth: END CASE closes one level, a BEGIN that starts
// a transaction opens none, and only the object-kind position of a CREATE
// statement decides whether it has a BEGIN … END body.
func TestSplitStatementsBlockDepth(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"mysql END CASE", "CREATE PROCEDURE p(v int) BEGIN CASE v WHEN 1 THEN SELECT 1; ELSE SELECT 2; END CASE; SELECT 3; END; SELECT 4;",
			[]string{"CREATE PROCEDURE p(v int) BEGIN CASE v WHEN 1 THEN SELECT 1; ELSE SELECT 2; END CASE; SELECT 3; END", "SELECT 4"}},
		{"CASE right after a block END", "CREATE PROCEDURE p(v int) BEGIN BEGIN SELECT 1; END; CASE v WHEN 1 THEN SELECT 2; END CASE; END; SELECT 5;",
			[]string{"CREATE PROCEDURE p(v int) BEGIN BEGIN SELECT 1; END; CASE v WHEN 1 THEN SELECT 2; END CASE; END", "SELECT 5"}},
		{"t-sql BEGIN TRAN", "CREATE PROCEDURE p AS BEGIN BEGIN TRAN; UPDATE t SET a = 1; COMMIT; END; SELECT 1;",
			[]string{"CREATE PROCEDURE p AS BEGIN BEGIN TRAN; UPDATE t SET a = 1; COMMIT; END", "SELECT 1"}},
		{"t-sql BEGIN TRANSACTION and DISTRIBUTED", "CREATE PROC p AS BEGIN BEGIN TRANSACTION; BEGIN DISTRIBUTED TRANSACTION; COMMIT; COMMIT; END; SELECT 2;",
			[]string{"CREATE PROC p AS BEGIN BEGIN TRANSACTION; BEGIN DISTRIBUTED TRANSACTION; COMMIT; COMMIT; END", "SELECT 2"}},
		{"BEGIN WORK", "CREATE PROCEDURE p() BEGIN BEGIN WORK; COMMIT; END; SELECT 3;",
			[]string{"CREATE PROCEDURE p() BEGIN BEGIN WORK; COMMIT; END", "SELECT 3"}},
		{"keyword-named columns in a table", "CREATE TABLE ev (id int, trigger text, begin int); SELECT 11;",
			[]string{"CREATE TABLE ev (id int, trigger text, begin int)", "SELECT 11"}},
		{"view selecting a keyword-named column", "CREATE DEFINER = CURRENT_USER() VIEW v AS SELECT trigger, begin FROM ev; SELECT 12;",
			[]string{"CREATE DEFINER = CURRENT_USER() VIEW v AS SELECT trigger, begin FROM ev", "SELECT 12"}},
		{"definer user@host", "CREATE DEFINER = admin@localhost TRIGGER tr AFTER INSERT ON t FOR EACH ROW BEGIN SELECT 1; END; SELECT 13;",
			[]string{"CREATE DEFINER = admin@localhost TRIGGER tr AFTER INSERT ON t FOR EACH ROW BEGIN SELECT 1; END", "SELECT 13"}},
		{"quoted definer", "CREATE DEFINER='a'@'%' PROCEDURE p() BEGIN SELECT 1; END; SELECT 14;",
			[]string{"CREATE DEFINER='a'@'%' PROCEDURE p() BEGIN SELECT 1; END", "SELECT 14"}},
		{"or alter proc", "CREATE OR ALTER PROC p AS BEGIN SELECT 1; END; SELECT 15;",
			[]string{"CREATE OR ALTER PROC p AS BEGIN SELECT 1; END", "SELECT 15"}},
		{"or replace temporary function", "CREATE OR REPLACE TEMPORARY FUNCTION f() RETURNS int BEGIN RETURN 1; END; SELECT 16;",
			[]string{"CREATE OR REPLACE TEMPORARY FUNCTION f() RETURNS int BEGIN RETURN 1; END", "SELECT 16"}},
		{"CASE after END and a comma", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END, CASE WHEN 1 THEN 3 END; SELECT 4; END; SELECT 17;",
			[]string{"CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END, CASE WHEN 1 THEN 3 END; SELECT 4; END", "SELECT 17"}},
		{"CASE after END and an operator", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT (CASE WHEN 1 THEN 2 END) + CASE WHEN 1 THEN 3 END; END; SELECT 18;",
			[]string{"CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT (CASE WHEN 1 THEN 2 END) + CASE WHEN 1 THEN 3 END; END", "SELECT 18"}},
		{"CASE values in a row", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO a VALUES (CASE WHEN 1 THEN 2 END, CASE WHEN 1 THEN 3 END); END; SELECT 19;",
			[]string{"CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO a VALUES (CASE WHEN 1 THEN 2 END, CASE WHEN 1 THEN 3 END); END", "SELECT 19"}},
		{"END CASE across a comment", "CREATE PROCEDURE p(v int) BEGIN CASE v WHEN 1 THEN SELECT 1; END /* done */ CASE; SELECT 2; END; SELECT 20;",
			[]string{"CREATE PROCEDURE p(v int) BEGIN CASE v WHEN 1 THEN SELECT 1; END /* done */ CASE; SELECT 2; END", "SELECT 20"}},
		{"service broker BEGIN DIALOG and CONVERSATION", "CREATE PROCEDURE p AS BEGIN BEGIN DIALOG @h FROM SERVICE s TO SERVICE 't'; BEGIN CONVERSATION TIMER (@h) TIMEOUT = 5; END; SELECT 21;",
			[]string{"CREATE PROCEDURE p AS BEGIN BEGIN DIALOG @h FROM SERVICE s TO SERVICE 't'; BEGIN CONVERSATION TIMER (@h) TIMEOUT = 5; END", "SELECT 21"}},
		{"unquoted definer host", "CREATE DEFINER=root@127.0.0.1 TRIGGER tr AFTER INSERT ON t FOR EACH ROW BEGIN SELECT 1; END; SELECT 22;",
			[]string{"CREATE DEFINER=root@127.0.0.1 TRIGGER tr AFTER INSERT ON t FOR EACH ROW BEGIN SELECT 1; END", "SELECT 22"}},
		{"hyphenated definer host", "CREATE DEFINER=app@db-1.example.com PROCEDURE p() BEGIN SELECT 1; END; SELECT 23;",
			[]string{"CREATE DEFINER=app@db-1.example.com PROCEDURE p() BEGIN SELECT 1; END", "SELECT 23"}},
		{"escape string with an escaped quote", `INSERT INTO t VALUES (E'it\'s; here'); SELECT 24;`,
			[]string{`INSERT INTO t VALUES (E'it\'s; here')`, "SELECT 24"}},
		{"lowercase escape string ending in a backslash", `INSERT INTO t VALUES (e'a\\'); SELECT 25;`,
			[]string{`INSERT INTO t VALUES (e'a\\')`, "SELECT 25"}},
		{"plain string ending in a backslash", `INSERT INTO t VALUES ('C:\'); SELECT 26;`,
			[]string{`INSERT INTO t VALUES ('C:\')`, "SELECT 26"}},
		{"word ending in e before a string", `SELECT name'x\', 1; SELECT 27;`,
			[]string{`SELECT name'x\', 1`, "SELECT 27"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := splitStatements(c.in, syntax{}); !reflect.DeepEqual(got, c.want) {
				t.Errorf("\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

// TestParseStatementsBlockChecks: a StatementBegin block runs as one statement,
// and the refusal checks see every statement inside it; body marks where the
// block's first CREATE TRIGGER / PROCEDURE / FUNCTION starts.
func TestParseStatementsBlockChecks(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		checks []string
		body   int
	}{
		{"rebuild behind a comment", "-- +goose StatementBegin\n-- rebuild\nPRAGMA foreign_keys=OFF;\nDROP TABLE parent;\n-- +goose StatementEnd",
			[]string{"PRAGMA foreign_keys=OFF", "DROP TABLE parent"}, 2},
		{"transaction control", "-- +goose StatementBegin\nBEGIN;\nCREATE TABLE x (a int);\nCOMMIT;\n-- +goose StatementEnd",
			[]string{"BEGIN", "CREATE TABLE x (a int)", "COMMIT"}, 3},
		{"a body the splitter cuts", "-- +goose StatementBegin\nPRAGMA foreign_keys=OFF;\nCREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO a (end) VALUES (1); END;\n-- +goose StatementEnd",
			[]string{"PRAGMA foreign_keys=OFF", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO a (end) VALUES (1)", "END"}, 1},
		{"procedure without a body", "-- +goose StatementBegin\nCREATE PROCEDURE p AS SET XACT_ABORT ON; BEGIN TRAN; COMMIT;\n-- +goose StatementEnd",
			[]string{"CREATE PROCEDURE p AS SET XACT_ABORT ON", "BEGIN TRAN", "COMMIT"}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stmts, err := parseStatements(c.in, syntax{})
			if err != nil {
				t.Fatal(err)
			}
			if len(stmts) != 1 || !reflect.DeepEqual(stmts[0].checks, c.checks) || stmts[0].body != c.body {
				t.Errorf("\n got: %+v\nwant one statement checking %q with body %d", stmts, c.checks, c.body)
			}
		})
	}
}

// TestSplitStatementsDollarInIdentifier: a '$' inside an identifier does not
// open a dollar quote, so the statement after it still splits off.
func TestSplitStatementsDollarInIdentifier(t *testing.T) {
	got := splitStatements("CREATE TABLE a$x$b (id int); SELECT 1;", syntax{})
	if want := []string{"CREATE TABLE a$x$b (id int)", "SELECT 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("\n got: %q\nwant: %q", got, want)
	}
}

func TestRefusalChecks(t *testing.T) {
	for _, c := range []struct {
		stmt       string
		txControl  string
		conn, body bool // connScoped outside and inside a body
	}{
		{"BEGIN", "BEGIN", true, false},
		{"begin transaction", "BEGIN", true, false},
		{"BEGIN ISOLATION LEVEL SERIALIZABLE", "BEGIN", true, false},
		{"BEGIN TRY SELECT 1", "", false, false},
		{"BEGIN\n  SELECT 1", "", false, false},
		{"START TRANSACTION", "START TRANSACTION", true, false},
		{"START x", "", false, false},
		{"commit", "COMMIT", true, false},
		{"ABORT", "ABORT", true, false},
		{"END", "END", true, false},
		{"END WORK", "END", true, false},
		{"END IF", "", false, false},
		{"ROLLBACK", "ROLLBACK", true, false},
		{"ROLLBACK TO s", "", false, false},
		{"ROLLBACK TRANSACTION TO SAVEPOINT s", "", false, false},
		{"PRAGMA foreign_keys = OFF", "", true, true},
		{"ATTACH 'x.db' AS x", "", true, true},
		{"DETACH x", "", true, true},
		{"SET search_path TO x", "", true, false},
		{"USE app", "", true, false},
		{"SELECT 1", "", false, false},
		{"", "", false, false},
	} {
		w := words(c.stmt)
		if got := txControl(w); got != c.txControl {
			t.Errorf("txControl(%q) = %q, want %q", c.stmt, got, c.txControl)
		}
		if got := connScoped(w, false); got != c.conn {
			t.Errorf("connScoped(%q, false) = %v, want %v", c.stmt, got, c.conn)
		}
		if got := connScoped(w, true); got != c.body {
			t.Errorf("connScoped(%q, true) = %v, want %v", c.stmt, got, c.body)
		}
		wantUnsafe := c.txControl != "" || foreignKeysPragmaSet(w)
		if got := txUnsafe(w, false) != ""; got != wantUnsafe {
			t.Errorf("txUnsafe(%q, false) = %v, want %v", c.stmt, got, wantUnsafe)
		}
		if got := txUnsafe(w, true) != ""; got != foreignKeysPragmaSet(w) {
			t.Errorf("txUnsafe(%q, true) = %v, want %v", c.stmt, got, foreignKeysPragmaSet(w))
		}
	}
}

func TestSplitStatementsDialectSyntax(t *testing.T) {
	var (
		sqlite   = syntaxOf(sqlgen.SQLite.Features())
		postgres = syntaxOf(sqlgen.Postgres.Features())
		mysql    = syntaxOf(sqlgen.MySQL.Features())
		mariadb  = syntaxOf(sqlgen.MySQLFor(sqlgen.MySQLServer{MariaDBComments: true}).Features())
		mssql    = syntaxOf(sqlgen.MSSQL.Features())
		// plainMySQL is a MySQL session whose sql_mode has NO_BACKSLASH_ESCAPES.
		plainMySQL = syntaxOf(sqlgen.MySQLFor(sqlgen.MySQLServer{NoBackslashEscapes: true}).Features())
	)
	cases := []struct {
		name string
		syn  syntax
		in   string
		want []string
	}{
		{"optimizer hint reaches the server", mysql, "SELECT /*+ INDEX(t i) */ a FROM t; SELECT 2;",
			[]string{"SELECT /*+ INDEX(t i) */ a FROM t", "SELECT 2"}},
		{"block comments inside a statement are kept, line comments dropped", postgres, "SELECT a -- the key\n  , b /* and b */ FROM t; -- after\n",
			[]string{"SELECT a \n  , b /* and b */ FROM t"}},
		{"a line comment without a space never reaches MySQL", mysql, "SELECT 1 --note\n, 2 # more\n;",
			[]string{"SELECT 1 \n, 2"}},
		{"two minus signs before a number on MySQL", mysql, "UPDATE t SET x = x--1 WHERE id = 1; UPDATE t SET x = y --1, z = (y)--y, w = w - --@a WHERE id = 2;",
			[]string{"UPDATE t SET x = x--1 WHERE id = 1", "UPDATE t SET x = y --1, z = (y)--y, w = w - --@a WHERE id = 2"}},
		{"comments without a space on MySQL", mysql, "--1 first\nCREATE TABLE a (--1st\n  x int,--2nd\n  y int --the 3rd\n);--1 more\n--\nSELECT 1--\n;",
			[]string{"CREATE TABLE a (\n  x int,\n  y int \n)", "SELECT 1"}},
		{"two minus signs elsewhere", postgres, "UPDATE t SET x = x--1 WHERE id = 1\n;", []string{"UPDATE t SET x = x"}},
		{"comments before and after a statement are dropped", sqlite, "-- create a\n/* note */ CREATE TABLE a (x int) -- done\n; /* only a comment */;",
			[]string{"CREATE TABLE a (x int)"}},
		{"executable comment on MySQL", mysql, "/*!40101 SET @OLD_SQL_MODE=@@SQL_MODE */;\nCREATE TABLE a (x int) /*!50100 ENGINE=InnoDB */;",
			[]string{"/*!40101 SET @OLD_SQL_MODE=@@SQL_MODE */", "CREATE TABLE a (x int) /*!50100 ENGINE=InnoDB */"}},
		{"executable comment is a comment elsewhere", postgres, "/*!40101 SET x=1 */;\nSELECT 1;", []string{"SELECT 1"}},
		{"MariaDB executable comment on MariaDB", mariadb, "/*M!100100 CREATE TABLE a (x int) */;\nSELECT 1 /*M! + 1 */;",
			[]string{"/*M!100100 CREATE TABLE a (x int) */", "SELECT 1 /*M! + 1 */"}},
		{"MySQL's executable comment on MariaDB", mariadb, "/*!40101 SET @a = 1 */;", []string{"/*!40101 SET @a = 1 */"}},
		{"MariaDB executable comment is a comment on MySQL", mysql, "/*M!100100 CREATE TABLE a (x int) */;\nSELECT 1 /*M! + 1 */;",
			[]string{"SELECT 1"}},
		{"the M of a MariaDB executable comment is a capital", mariadb, "/*m! SELECT 1 */; /*M SELECT 2 */; SELECT 3;", []string{"SELECT 3"}},
		{"hash comment on MySQL", mysql, "# it's a note\nSELECT 1; # and; this\nSELECT 2;",
			[]string{"SELECT 1", "SELECT 2"}},
		{"hash is an operator on Postgres", postgres, "SELECT 5 # 3; SELECT 2;", []string{"SELECT 5 # 3", "SELECT 2"}},
		{"nested comment on Postgres", postgres, "/* a /* b */ ; c */ SELECT 1;", []string{"SELECT 1"}},
		{"nested comment on SQL Server", mssql, "/* a /* b */ ; c */ SELECT 1;", []string{"SELECT 1"}},
		{"comments don't nest on SQLite", sqlite, "/* a /* b */ SELECT 1; SELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		{"array subscript on Postgres", postgres, "SELECT ARRAY['a]'][1]; SELECT (ARRAY[';'])[1]; SELECT 2;",
			[]string{"SELECT ARRAY['a]'][1]", "SELECT (ARRAY[';'])[1]", "SELECT 2"}},
		{"bracket identifier on SQL Server", mssql, "SELECT [a;b] FROM t; SELECT 2;", []string{"SELECT [a;b] FROM t", "SELECT 2"}},
		{"a closing bracket in an identifier", mssql, "SELECT [a]] -- 'b] FROM t; SELECT 2;", []string{"SELECT [a]] -- 'b] FROM t", "SELECT 2"}},
		{"bracket identifier on SQLite", sqlite, "SELECT [a;b] FROM t; SELECT 2;", []string{"SELECT [a;b] FROM t", "SELECT 2"}},
		{"GO separates batches on SQL Server", mssql, "CREATE TABLE a (x int)\nGO\nCREATE TABLE b (y int)\n  go  \r\n",
			[]string{"CREATE TABLE a (x int)", "CREATE TABLE b (y int)"}},
		{"a batch runs whole", mssql, "CREATE PROCEDURE p AS\n  SET NOCOUNT ON;\n  SELECT 1;\nGO\nDECLARE @n int = 1;\nSELECT @n;\nGO",
			[]string{"CREATE PROCEDURE p AS\n  SET NOCOUNT ON;\n  SELECT 1;", "DECLARE @n int = 1;\nSELECT @n;"}},
		{"GO inside a string, a comment or a longer line", mssql, "SELECT '\nGO\n'; /*\nGO\n*/ SELECT 2;\nGOTO x;\nGO 5",
			[]string{"SELECT '\nGO\n'", "SELECT 2", "GOTO x", "GO 5"}},
		{"GO is a word elsewhere", postgres, "SELECT 1\nGO\n;", []string{"SELECT 1\nGO"}},
		{"comment-only batch", mssql, "-- nothing\nGO\nSELECT 1\nGO\n", []string{"SELECT 1"}},
		{"a backslash escapes a quote on MySQL", mysql, `INSERT INTO t VALUES ('it\'s; ok', "a \"b; c\"", 'a\\'); SELECT 'x;y';`,
			[]string{`INSERT INTO t VALUES ('it\'s; ok', "a \"b; c\"", 'a\\')`, "SELECT 'x;y'"}},
		{"an escaped backslash before a quote on MySQL", mysql, `SELECT '\\\'; x'; SELECT 2;`, []string{`SELECT '\\\'; x'`, "SELECT 2"}},
		{"a backslash escapes a quote on MariaDB", mariadb, `SELECT 'it\'s; ok'; SELECT 2;`, []string{`SELECT 'it\'s; ok'`, "SELECT 2"}},
		{"a backslash is text under NO_BACKSLASH_ESCAPES", plainMySQL, `SELECT 'C:\'; SELECT 'it''s; ok'; SELECT "a\"; SELECT 2;`,
			[]string{`SELECT 'C:\'`, "SELECT 'it''s; ok'", `SELECT "a\"`, "SELECT 2"}},
		{"a backslash is text on Postgres outside E strings", postgres, `SELECT 'C:\'; SELECT E'it\'s; ok';`,
			[]string{`SELECT 'C:\'`, `SELECT E'it\'s; ok'`}},
		{"a backtick identifier takes no escapes on MySQL", mysql, "SELECT `a\\`; SELECT 2;", []string{"SELECT `a\\`", "SELECT 2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := splitStatements(c.in, c.syn); !reflect.DeepEqual(got, c.want) {
				t.Errorf("\n got: %q\nwant: %q", got, c.want)
			}
		})
	}
}

// TestBatchChecks: the refusal checks see each statement of a GO batch and of
// a statement with comments, without the comments.
func TestBatchChecks(t *testing.T) {
	m := New(liteorm.New(&recQuerier{}, sqlgen.MSSQL))
	for _, body := range []string{
		"CREATE TABLE a (x int);\nCOMMIT;\nGO\nSELECT 1\nGO",
		"/* first */ COMMIT /* then */;",
	} {
		err := m.checkStep(t.Context(), Migration{Version: 1, Name: "c", Up: body}, dirUp)
		if err == nil || !strings.Contains(err.Error(), "the step issues its own COMMIT") {
			t.Errorf("checkStep(%q) = %v, want a COMMIT refusal", body, err)
		}
	}
	// On MySQL a step runs outside a transaction, where transaction control is
	// connection-scoped; the check reads the SQL of an executable comment.
	my := New(liteorm.New(&recQuerier{}, sqlgen.MySQL))
	if err := my.checkStep(t.Context(), Migration{Version: 1, Name: "c", Up: "/*!40101 COMMIT */;"}, dirUp); err == nil || !strings.Contains(err.Error(), `"COMMIT" is connection-scoped`) {
		t.Errorf("checkStep on MySQL = %v, want COMMIT refused as connection-scoped", err)
	}
	if err := m.checkStep(t.Context(), Migration{Version: 1, Name: "c", Up: "CREATE PROCEDURE p AS\nBEGIN TRY\n  SELECT 1;\nEND TRY\nBEGIN CATCH\n  ROLLBACK;\nEND CATCH\nGO"}, dirUp); err != nil {
		t.Errorf("a procedure body's ROLLBACK refused: %v", err)
	}
}

// TestRunnerSendsDialectStatements: the runner splits a step with its session
// dialect's syntax and sends each statement with its comments.
func TestRunnerSendsDialectStatements(t *testing.T) {
	cases := []struct {
		d    dialect.Dialect
		body string
		want []string
	}{
		{sqlgen.MySQL, "# setup\n/*!40101 CREATE TABLE t (x int) */;\nSELECT /*+ NO_ICP(t) */ x FROM t;",
			[]string{"/*!40101 CREATE TABLE t (x int) */", "SELECT /*+ NO_ICP(t) */ x FROM t"}},
		{sqlgen.MSSQL, "CREATE TABLE a (x int)\nGO\nCREATE PROCEDURE p AS SELECT 1; SELECT 2;\nGO\n",
			[]string{"CREATE TABLE a (x int)", "CREATE PROCEDURE p AS SELECT 1; SELECT 2;"}},
	}
	ctx := context.Background()
	for _, c := range cases {
		q := &recQuerier{}
		tx, err := liteorm.New(q, c.d).Begin(ctx) // steps run inline, with no ledger read inside a step transaction
		if err != nil {
			t.Fatal(err)
		}
		m := New(tx)
		if _, err := m.Up(ctx, []Migration{{Version: 1, Name: "s", Up: c.body}}); err != nil {
			t.Fatalf("%s: Up: %v", c.d.Name(), err)
		}
		var got []string
		for _, s := range q.stmts {
			if slices.Contains(c.want, s) {
				got = append(got, s)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: sent %q, want %q among them", c.d.Name(), q.stmts, c.want)
		}
	}
}
