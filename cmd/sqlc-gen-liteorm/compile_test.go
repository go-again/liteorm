package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
)

// TestGeneratedCompiles writes the plugin's output into a throwaway module that
// requires the real liteorm root (driver-free, so it resolves offline) and runs
// `go build` — proving the emitted code compiles against liteorm's actual
// runtime API, not just that it parses.
func TestGeneratedCompiles(t *testing.T) {
	req := &plugin.GenerateRequest{
		PluginOptions: []byte(`{"package":"db"}`),
		Queries: []*plugin.Query{
			{Name: "GetA", Cmd: ":one", Text: "SELECT id, name FROM a WHERE id = $1",
				Columns: []*plugin.Column{col("id", "bigint", true), col("name", "text", false)},
				Params:  []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}}},
			{Name: "ListA", Cmd: ":many", Text: "SELECT id, name FROM a",
				Columns: []*plugin.Column{col("id", "bigint", true), col("name", "text", false)}},
			{Name: "CountA", Cmd: ":one", Text: "SELECT count(*) FROM a",
				Columns: []*plugin.Column{col("n", "bigint", true)}},
			{Name: "DelA", Cmd: ":exec", Text: "DELETE FROM a WHERE id = $1",
				Params: []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}}},
			{Name: "InsA", Cmd: ":execlastid", Text: "INSERT INTO a (name) VALUES (?)",
				Params: []*plugin.Parameter{{Number: 1, Column: col("name", "text", true)}}},
		},
	}
	compileGenerated(t, req)
}

// A request with no queries generates a file that compiles.
func TestGeneratedEmptyCompiles(t *testing.T) {
	compileGenerated(t, &plugin.GenerateRequest{PluginOptions: []byte(`{"package":"db"}`)})
}

// TestGeneratedNamesCompile: parameters that share a name, row fields whose
// distinct columns map to one Go name, and parameters named like the
// function's fixed parameters, its locals or the packages the file imports, are
// renamed so the file still compiles.
func TestGeneratedNamesCompile(t *testing.T) {
	req := &plugin.GenerateRequest{
		PluginOptions: []byte(`{"package":"db"}`),
		Queries: []*plugin.Query{
			{Name: "JoinAB", Cmd: ":many", Text: `SELECT a.user_id, b."User_ID" FROM a JOIN b ON a.id = $1 AND b.id = $2`,
				Columns: []*plugin.Column{col("user_id", "bigint", true), col("User_ID", "bigint", true)},
				Params:  []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}, {Number: 2, Column: col("id", "bigint", true)}}},
			{Name: "Shadow", Cmd: ":one", Text: "SELECT x, y FROM a WHERE ctx = $1 AND rows = $2 AND query = $3 AND err = $4 AND sess = $5 AND type = $6 AND shadow_sql = $7",
				Columns: []*plugin.Column{col("x", "bigint", true), col("y", "text", true)},
				Params: []*plugin.Parameter{
					{Number: 1, Column: col("ctx", "text", true)}, {Number: 2, Column: col("rows", "bigint", true)},
					{Number: 3, Column: col("query", "text", true)}, {Number: 4, Column: col("err", "text", true)},
					{Number: 5, Column: col("sess", "text", true)}, {Number: 6, Column: col("type", "text", true)},
					{Number: 7, Column: col("shadow_sql", "text", true)},
				}},
			{Name: "ScalarShadow", Cmd: ":one", Text: "SELECT n FROM a WHERE zero = $1 AND context = $2 AND liteorm = $3 AND time = $4",
				Columns: []*plugin.Column{col("n", "bigint", true)},
				Params: []*plugin.Parameter{
					{Number: 1, Column: col("zero", "bigint", true)}, {Number: 2, Column: col("context", "text", true)},
					{Number: 3, Column: col("liteorm", "text", true)}, {Number: 4, Column: col("time", "timestamptz", true)},
				}},
			{Name: "LastID", Cmd: ":execlastid", Text: "INSERT INTO a (res, li, ok) VALUES (?, ?, ?)",
				Params: []*plugin.Parameter{{Number: 1, Column: col("res", "text", true)}, {Number: 2, Column: col("li", "text", true)}, {Number: 3, Column: col("ok", "bool", true)}}},
		},
	}
	src := compileGenerated(t, req)
	for _, w := range []string{
		"func JoinAB(ctx context.Context, sess liteorm.Session, id int64, id2 int64) ([]JoinABRow, error)",
		"UserID  int64 `db:\"user_id\"`",
		"UserID2 int64 `db:\"User_ID\"`",
		"ctx2 string, rows2 int64, query2 string, err2 string, sess2 string, type_ string, shadowSQL2 string",
		"zero2 int64, context2 string, liteorm2 string, time2 time.Time",
		"res2 string, li2 string, ok2 bool",
	} {
		if !strings.Contains(src, w) {
			t.Errorf("generated source missing %q\n--- got ---\n%s", w, src)
		}
	}
}

// compileGenerated runs the plugin on req, writes its output into a throwaway
// module that requires the real liteorm root (driver-free, so it resolves
// offline) and runs `go build`, failing t if either step fails. It returns the
// generated source.
func compileGenerated(t *testing.T, req *plugin.GenerateRequest) string {
	t.Helper()
	resp, err := generate(req)
	if err != nil {
		t.Fatal(err)
	}

	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	src := resp.GetFiles()[0].GetContents()
	if err := os.WriteFile(filepath.Join(dir, "query.liteorm.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	gomod := "module sqlcgen_compile_test\n\ngo 1.26.0\n\nrequire liteorm.org v0.0.0\n\nreplace liteorm.org => " + root + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated code failed to compile against liteorm runtime: %v\n%s\n--- source ---\n%s", err, out, src)
	}
	return string(src)
}

// Columns whose names are not Go identifiers (a leading digit, a hyphen, a
// slash, a non-ASCII letter) still name valid parameters and row fields.
func TestGeneratedOddColumnNamesCompile(t *testing.T) {
	odd := []*plugin.Column{col("2fa", "text", true), col("first-name", "text", true), col("a/b", "text", false), col("éclat", "text", true), col("日本", "text", true)}
	var params []*plugin.Parameter
	for i, c := range odd {
		params = append(params, &plugin.Parameter{Number: int32(i + 1), Column: c})
	}
	src := compileGenerated(t, &plugin.GenerateRequest{
		PluginOptions: []byte(`{"package":"db"}`),
		Queries: []*plugin.Query{
			{Name: "ListOdd", Cmd: ":many", Text: `SELECT "2fa", "first-name", "a/b", "éclat", "日本" FROM t`, Columns: odd},
			{Name: "SetOdd", Cmd: ":exec", Text: `UPDATE t SET "2fa" = $1, "first-name" = $2, "a/b" = $3, "éclat" = $4, "日本" = $5`, Params: params},
		},
	})
	for _, w := range []string{
		"arg2fa string, firstName string, aB *string, éclat string, 日本 string",
		"Col2fa    string  `db:\"2fa\"`",
		"FirstName string  `db:\"first-name\"`",
		"Col日本     string  `db:\"日本\"`",
	} {
		if !strings.Contains(src, w) {
			t.Errorf("generated source missing %s\n%s", w, src)
		}
	}
}
