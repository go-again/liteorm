package gen

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

const sampleSQL = `
-- name: GetUser :one
-- liteorm:result User
-- liteorm:arg id int64
SELECT id, name, email FROM users WHERE id = ?;

-- name: ListActive :many
-- liteorm:result User
SELECT id, name, email FROM users WHERE active = ? ORDER BY name;

-- name: CountUsers :one
-- liteorm:result int64
SELECT count(*) FROM users;

-- name: Deactivate :exec
UPDATE users SET active = 0 WHERE id = ?;

-- name: PurgeStale :execrows
DELETE FROM users WHERE last_seen < ?;

-- name: InsertUser :execlastid
INSERT INTO users (name, email) VALUES (?, ?);
`

func TestParseQueries(t *testing.T) {
	qs, err := ParseQueries(sampleSQL)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 6 {
		t.Fatalf("parsed %d queries, want 6", len(qs))
	}
	get := qs[0]
	if get.Name != "GetUser" || get.Cmd != CmdOne || get.Result != "User" {
		t.Errorf("GetUser parsed as %+v", get)
	}
	if len(get.Args) != 1 || get.Args[0].Name != "id" || get.Args[0].Type != "int64" {
		t.Errorf("GetUser args = %+v", get.Args)
	}
	if strings.Contains(get.SQL, ";") {
		t.Errorf("trailing semicolon not stripped: %q", get.SQL)
	}
	// ListActive has one ? but no arg directive → auto-named arg1, type any.
	la := qs[1]
	if len(la.Args) != 1 || la.Args[0].Name != "arg1" || la.Args[0].Type != "any" {
		t.Errorf("ListActive auto-arg = %+v", la.Args)
	}
	// CountUsers has no placeholders → no args.
	if len(qs[2].Args) != 0 {
		t.Errorf("CountUsers args = %+v, want none", qs[2].Args)
	}
	// InsertUser has two ?.
	if len(qs[5].Args) != 2 {
		t.Errorf("InsertUser args = %+v, want 2", qs[5].Args)
	}
}

func TestWriteQueries(t *testing.T) {
	qs, err := ParseQueries(sampleSQL)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := WriteQueries(&b, "models", qs); err != nil {
		t.Fatalf("WriteQueries (also gofmt/parse-validates the output): %v", err)
	}
	out := b.String()
	wants := []string{
		"package models",
		`const getUserSQL = `,
		"func GetUser(ctx context.Context, sess liteorm.Session, id int64) (User, error)",
		"return zero, liteorm.ErrNoRows",
		"func ListActive(ctx context.Context, sess liteorm.Session, arg1 any) ([]User, error)",
		"func CountUsers(ctx context.Context, sess liteorm.Session) (int64, error)",
		"func Deactivate(ctx context.Context, sess liteorm.Session, arg1 any) error",
		"func PurgeStale(ctx context.Context, sess liteorm.Session, arg1 any) (int64, error)",
		"res.RowsAffected()",
		"func InsertUser(ctx context.Context, sess liteorm.Session, arg1 any, arg2 any) (int64, error)",
		"liteorm.LastInsertIder",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("generated source missing %q\n--- got ---\n%s", w, out)
		}
	}
}

func TestParseQueriesErrors(t *testing.T) {
	if _, err := ParseQueries("-- name: Bad :one\nSELECT 1;"); err == nil {
		t.Error(":one without a result directive should error")
	}
	if _, err := ParseQueries("-- name: Bad :frobnicate\nSELECT 1;"); err == nil {
		t.Error("unknown command should error")
	}
}

func TestPlaceholderCountDollar(t *testing.T) {
	// Postgres-style: highest $N wins, even out of order / repeated.
	if n := placeholderCount("SELECT $2, $1, $1 FROM t", 0); n != 2 {
		t.Errorf("dollar placeholder count = %d, want 2", n)
	}
}

func TestPlaceholderCountSkipsQuotedTextAndComments(t *testing.T) {
	cases := []struct {
		sql  string
		want int
	}{
		{"SELECT '?', $1 -- $2\n", 1},
		{"SELECT 'a?b' WHERE x = ?", 1},
		{"SELECT /* ? */ ? FROM t", 1},
		{"SELECT /* $3 */ $1 FROM t", 1},
		{"SELECT \"col?\", `x?` FROM t WHERE a = ? AND b = ?", 2},
		{"SELECT 'it''s ?' WHERE a = ?", 1},
		{"SELECT E'it\\'s ?' WHERE a = ?", 1},
		{"SELECT $$ $5 ? $$, $tag$ $7 $tag$ WHERE a = $2", 2},
		{"SELECT [col?] FROM t WHERE a = ?", 1},
		{"SELECT arr[$2] FROM t WHERE a = $1", 2},
		{"SELECT t$1 FROM t WHERE a = ? AND b = ?", 2},
		{"SELECT data ? 'k' FROM t WHERE id = $1", 1}, // jsonb ? operator
		{"-- name: x\nSELECT 1", 0},
	}
	for _, c := range cases {
		if got := placeholderCount(c.sql, 0); got != c.want {
			t.Errorf("placeholderCount(%q) = %d, want %d", c.sql, got, c.want)
		}
	}
}

func TestWriteQueriesBacktickSQL(t *testing.T) {
	qs, err := ParseQueries("-- name: G :exec\nDELETE FROM `t`")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := WriteQueries(&b, "db", qs); err != nil {
		t.Fatalf("WriteQueries: %v", err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", b.String(), 0)
	if err != nil {
		t.Fatalf("generated source is not valid Go: %v\n%s", err, b.String())
	}
	if got := constValue(t, f, "gSQL"); got != "DELETE FROM `t`" {
		t.Errorf("gSQL = %q, want the SQL unchanged", got)
	}
}

func TestSQLLiteral(t *testing.T) {
	for _, sql := range []string{"SELECT 1", "SELECT `a`", "SELECT 1\r\nFROM t", "SELECT '\x00'", "SELECT '\xff'", "SELECT '\uFEFF'"} {
		lit := sqlLiteral(sql)
		got, err := strconv.Unquote(lit)
		if err != nil || got != sql {
			t.Errorf("sqlLiteral(%q) = %s, which reads back as %q (%v)", sql, lit, got, err)
		}
		if _, err := parser.ParseExpr(lit); err != nil {
			t.Errorf("sqlLiteral(%q) = %s is not a Go expression: %v", sql, lit, err)
		}
	}
	if got := sqlLiteral("SELECT 1"); got != "`SELECT 1`" {
		t.Errorf("sqlLiteral without a backtick = %s, want a raw string", got)
	}
}

// TestWriteQueriesArgNamesCompile: directive argument names that repeat, or
// that name the function's fixed parameters, its locals, its SQL constant or an
// imported package, are renamed so the file compiles.
func TestWriteQueriesArgNamesCompile(t *testing.T) {
	src := `
-- name: GetUser :one
-- liteorm:result User
-- liteorm:arg id int64
-- liteorm:arg id int64
-- liteorm:arg ctx string
-- liteorm:arg rows int64
-- liteorm:arg query string
-- liteorm:arg getUserSQL string
SELECT id FROM users WHERE id = ? OR id = ? OR a = ? OR b = ? OR c = ? OR d = ?;

-- name: CountUsers :one
-- liteorm:result int64
-- liteorm:arg zero int64
-- liteorm:arg err string
-- liteorm:arg type string
-- liteorm:arg since time.Time
SELECT count(*) FROM users WHERE a = ? AND b = ? AND c = ? AND d > ?;

-- name: InsertUser :execlastid
-- liteorm:arg res string
-- liteorm:arg li string
-- liteorm:arg ok bool
-- liteorm:arg errors string
-- liteorm:arg liteorm string
-- liteorm:arg context string
INSERT INTO users (a, b, c, d, e, f) VALUES (?, ?, ?, ?, ?, ?);
`
	qs, err := ParseQueries(src)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := WriteQueries(&b, "db", qs); err != nil {
		t.Fatalf("WriteQueries: %v", err)
	}
	out := b.String()
	for _, w := range []string{
		"func GetUser(ctx context.Context, sess liteorm.Session, id int64, id2 int64, ctx2 string, rows2 int64, query2 string, getUserSQL2 string) (User, error)",
		"func CountUsers(ctx context.Context, sess liteorm.Session, zero2 int64, err2 string, type_ string, since time.Time) (int64, error)",
		"func InsertUser(ctx context.Context, sess liteorm.Session, res2 string, li2 string, ok2 bool, errors2 string, liteorm2 string, context2 string) (int64, error)",
		"\t\"time\"\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("generated source missing %q\n--- got ---\n%s", w, out)
		}
	}
	compileModule(t, map[string]string{
		"queries.go": out,
		"user.go":    "package db\n\ntype User struct {\n\tID int64 `db:\"id\"`\n}\n",
	})
}

// compileModule writes files into a throwaway module that requires the real
// liteorm root (driver-free, so it resolves offline) and runs go build.
func compileModule(t *testing.T, files map[string]string) {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files["go.mod"] = "module gen_compile_test\n\ngo 1.26.0\n\nrequire liteorm.org v0.0.0\n\nreplace liteorm.org => " + root + "\n"
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated code failed to compile: %v\n%s", err, out)
	}
}

// constValue returns the string value of the package-level constant name in f.
func constValue(t *testing.T, f *ast.File, name string) string {
	t.Helper()
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if vs.Names[0].Name != name {
				continue
			}
			v, err := strconv.Unquote(vs.Values[0].(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	t.Fatalf("no constant %s", name)
	return ""
}

// Every command constant emits a function; any other value is an error rather
// than an exec.
func TestWriteQueriesUnknownCommand(t *testing.T) {
	for _, cmd := range []QueryCmd{CmdOne, CmdMany, CmdExec, CmdExecRows, CmdExecResult, CmdExecLastID} {
		var buf bytes.Buffer
		if err := WriteQueries(&buf, "db", []Query{{Name: "Q", Cmd: cmd, SQL: "SELECT 1", Result: "int64"}}); err != nil {
			t.Errorf("WriteQueries(:%s): %v", cmd, err)
		} else if !strings.Contains(buf.String(), "func Q(") {
			t.Errorf("WriteQueries(:%s) emitted no function:\n%s", cmd, buf.String())
		}
	}
	for _, cmd := range []QueryCmd{"batchexec", ""} {
		var buf bytes.Buffer
		err := WriteQueries(&buf, "db", []Query{{Name: "Q", Cmd: cmd, SQL: "SELECT 1"}})
		if err == nil || !strings.Contains(err.Error(), `gen: query "Q" has unknown command "`+string(cmd)+`"`) {
			t.Errorf("WriteQueries with command %q: err = %v, want an unknown-command error", cmd, err)
		}
		if buf.Len() > 0 {
			t.Errorf("WriteQueries with command %q wrote:\n%s", cmd, buf.String())
		}
	}
}

// A query file with no queries imports nothing, so it compiles.
func TestWriteQueriesEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteQueries(&buf, "db", nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "import") {
		t.Errorf("an empty query file has imports:\n%s", buf.String())
	}
	compileModule(t, map[string]string{"queries.go": buf.String()})
}

// A repeated or invalid query name is an error naming it, and nothing is
// written, instead of a file that does not compile.
func TestWriteQueriesRejectsBadNames(t *testing.T) {
	one := func(name string) string { return "-- name: " + name + " :exec\nDELETE FROM t;\n" }
	for src, want := range map[string]string{
		one("GetUser") + one("GetUser"):    `"GetUser" and "GetUser" both declare GetUser`,
		one("GetUser") + one("getUser"):    `"GetUser" and "getUser" both declare getUserSQL`,
		one("GetUser") + one("getUserSQL"): `"GetUser" and "getUserSQL" both declare getUserSQL`,
		one("select"):                      `"select" is not a valid Go identifier`,
		one("1abc"):                        `"1abc" is not a valid Go identifier`,
		one("_"):                           `"_" is not a valid Go identifier`,
		one("query"):                       `"query" is the name of a package`,
		one("context"):                     `"context" is the name of a package`,
	} {
		qs, err := ParseQueries(src)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		err = WriteQueries(&buf, "db", qs)
		if err == nil || !strings.Contains(err.Error(), want) || buf.Len() != 0 {
			t.Errorf("%q: WriteQueries = %v (wrote %d bytes), want an error containing %s", src, err, buf.Len(), want)
		}
	}
}

// EmitQuery, the path the sqlc plugin takes, rejects an invalid name too.
func TestEmitQueryRejectsInvalidName(t *testing.T) {
	var b strings.Builder
	if err := EmitQuery(&b, Query{Name: "func", Cmd: CmdExec, SQL: "SELECT 1"}); err == nil || b.Len() != 0 {
		t.Fatalf("EmitQuery = %v (wrote %q), want an error", err, b.String())
	}
}

// WriteFile refuses a body that declares a name twice, which would not build.
func TestWriteFileRejectsRedeclaration(t *testing.T) {
	var im Imports
	im.Add("context")
	for body, name := range map[string]string{
		"const a = 1\n\nvar a = 2\n":                               "a",
		"type T struct{}\n\nfunc T() {}\n":                         "T",
		"func context() {}\n":                                      "context",
		"type T struct{}\n\nfunc (T) M() {}\n\nfunc (*T) N() {}\n": "",
	} {
		var buf bytes.Buffer
		err := WriteFile(&buf, "test", "p", im, body)
		if name == "" {
			if err != nil {
				t.Errorf("%q: %v", body, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "declares "+name+" more than once") || buf.Len() != 0 {
			t.Errorf("%q: WriteFile = %v (wrote %d bytes), want a redeclaration of %s", body, err, buf.Len(), name)
		}
	}
}

// With dialect.FeatBackslashEscapes a backslash escapes a quote in a '…' or
// "…" string, so the arguments of a MySQL query are counted as the server reads
// its markers; without it, as on SQLite, the backslash is text.
func TestParseQueriesBackslashEscapes(t *testing.T) {
	for _, c := range []struct {
		sql            string
		escapes, plain int
	}{
		// Read without escapes, 'it\' is the literal, and the quote after the
		// marker, never closed, opens nothing.
		{`SELECT CONCAT('it\'s ?', ?)`, 1, 2},
		{`SELECT CONCAT('it\'s ?', ?), 'a?'`, 1, 2},
		{`SELECT CONCAT("it\"s ?", ?), "a?"`, 1, 2},
		{`SELECT CONCAT('C:\', ?, 'x')`, 0, 1},
		{`SELECT 'a\'b', ?, 'c\'d'`, 1, 0},
		{`SELECT '\\', ?`, 1, 1},
		{`SELECT E'\'?', ?`, 1, 1},
		{"SELECT `a\\` FROM t WHERE x = ?", 1, 1},
	} {
		src := "-- name: Q :exec\n" + c.sql + ";\n"
		for _, run := range []struct {
			name string
			opts []ParseOption
			want int
		}{
			{"backslash escapes", []ParseOption{WithDialectFeatures(dialect.FeatBackslashEscapes)}, c.escapes},
			{"MySQL", []ParseOption{WithDialectFeatures(sqlgen.MySQL.Features())}, c.escapes},
			{"no option", nil, c.plain},
			{"SQLite", []ParseOption{WithDialectFeatures(sqlgen.SQLite.Features())}, c.plain},
		} {
			qs, err := ParseQueries(src, run.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(qs[0].Args); got != run.want {
				t.Errorf("%s: %s has %d arguments, want %d", run.name, c.sql, got, run.want)
			}
		}
	}
}

// WithDialectFeatures also says what is a comment, as the runtime's ? marker
// scanner reads it: '#' starts one on MySQL, a /*! … */ (and on MariaDB a
// /*M! … */) comment is SQL the server runs, so its markers count, and block
// comments nest on Postgres.
func TestParseQueriesDialectComments(t *testing.T) {
	mariadb := sqlgen.MySQLFor(sqlgen.MySQLServer{MariaDBComments: true}).Features()
	for _, c := range []struct {
		sql                            string
		none, mysql, mariadb, postgres int
	}{
		{"SELECT ? # why?\n, ?", 3, 2, 2, 3},
		{"SELECT ? # it's\n, ?", 2, 2, 2, 2}, // without '#' comments the quote, never closed, opens nothing
		{"SELECT ? /*! + ? */", 1, 2, 2, 1},
		{"SELECT ? /*M! + ? */", 1, 1, 2, 1},
		{"SELECT $1 /* a /* $3 */ $4 */ FROM t", 4, 4, 4, 1},
		{"SELECT ? -- why?\n, ? /* and? */", 2, 2, 2, 2},
	} {
		src := "-- name: Q :exec\n" + c.sql + ";\n"
		for _, run := range []struct {
			name string
			opts []ParseOption
			want int
		}{
			{"no option", nil, c.none},
			{"MySQL", []ParseOption{WithDialectFeatures(sqlgen.MySQL.Features())}, c.mysql},
			{"MariaDB", []ParseOption{WithDialectFeatures(mariadb)}, c.mariadb},
			{"Postgres", []ParseOption{WithDialectFeatures(sqlgen.Postgres.Features())}, c.postgres},
		} {
			qs, err := ParseQueries(src, run.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(qs[0].Args); got != run.want {
				t.Errorf("%s: %q has %d arguments, want %d", run.name, c.sql, got, run.want)
			}
		}
	}
}
