package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
)

func col(name, typ string, notNull bool) *plugin.Column {
	return &plugin.Column{Name: name, NotNull: notNull, Type: &plugin.Identifier{Name: typ}}
}

func TestGenerate(t *testing.T) {
	req := &plugin.GenerateRequest{
		PluginOptions: []byte(`{"package":"db"}`),
		Queries: []*plugin.Query{
			{
				Name: "GetAuthor", Cmd: ":one",
				Text:    "SELECT id, name, bio FROM authors WHERE id = $1",
				Columns: []*plugin.Column{col("id", "bigint", true), col("name", "text", true), col("bio", "text", false)},
				Params:  []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}},
			},
			{
				Name: "ListAuthors", Cmd: ":many",
				Text:    "SELECT id, name, bio FROM authors ORDER BY name",
				Columns: []*plugin.Column{col("id", "bigint", true), col("name", "text", true), col("bio", "text", false)},
			},
			{
				Name: "CountAuthors", Cmd: ":one",
				Text:    "SELECT count(*) FROM authors",
				Columns: []*plugin.Column{col("count", "bigint", true)},
			},
			{
				Name: "DeleteAuthor", Cmd: ":exec",
				Text:   "DELETE FROM authors WHERE id = $1",
				Params: []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}},
			},
			{
				Name: "CreateAuthor", Cmd: ":execlastid",
				Text:   "INSERT INTO authors (name, bio) VALUES (?, ?)",
				Params: []*plugin.Parameter{{Number: 1, Column: col("name", "text", true)}, {Number: 2, Column: col("bio", "text", false)}},
			},
		},
	}

	resp, err := generate(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetFiles()) != 1 {
		t.Fatalf("expected 1 file, got %d", len(resp.GetFiles()))
	}
	f := resp.GetFiles()[0]
	if f.GetName() != "query.liteorm.go" {
		t.Errorf("file name = %q", f.GetName())
	}
	src := string(f.GetContents())

	// Output must be valid Go.
	if _, perr := parser.ParseFile(token.NewFileSet(), "", src, parser.ParseComments); perr != nil {
		t.Fatalf("generated source is not valid Go: %v\n%s", perr, src)
	}

	wants := []string{
		"package db",
		`liteorm "liteorm.org"`,
		`"liteorm.org/query"`,
		"type GetAuthorRow struct {",
		"`db:\"id\"`",
		"`db:\"name\"`",
		"*string `db:\"bio\"`", // nullable → pointer
		"func GetAuthor(ctx context.Context, sess liteorm.Session, id int64) (GetAuthorRow, error)",
		"func ListAuthors(ctx context.Context, sess liteorm.Session) ([]ListAuthorsRow, error)",
		"func CountAuthors(ctx context.Context, sess liteorm.Session) (int64, error)", // scalar
		"func DeleteAuthor(ctx context.Context, sess liteorm.Session, id int64) error",
		"func CreateAuthor(ctx context.Context, sess liteorm.Session, name string, bio *string) (int64, error)",
		"liteorm.LastInsertIder",
	}
	for _, w := range wants {
		if !strings.Contains(src, w) {
			t.Errorf("generated source missing %q\n--- got ---\n%s", w, src)
		}
	}
}

func TestGoTypeMapping(t *testing.T) {
	cases := []struct {
		typ     string
		notNull bool
		array   bool
		want    string
	}{
		{"bigint", true, false, "int64"},
		{"text", true, false, "string"},
		{"text", false, false, "*string"},
		{"boolean", true, false, "bool"},
		{"timestamptz", true, false, "time.Time"},
		{"numeric", true, false, "string"},
		{"text", true, true, "[]string"},
		{"bytea", false, false, "[]byte"},
		{"weirdtype", true, false, "any"},
		{"weirdtype", false, false, "any"},
		{"weirdtype", false, true, "[]any"},
		// sqlc's SQLite engine sends the declared type with its length.
		{"varchar(255)", true, false, "string"},
		{"VARCHAR(255)", false, false, "*string"},
		{"decimal(10,2)", true, false, "string"},
	}
	for _, c := range cases {
		got := goType(&plugin.Column{Type: &plugin.Identifier{Name: c.typ}, NotNull: c.notNull, IsArray: c.array})
		if got != c.want {
			t.Errorf("goType(%s notNull=%v array=%v) = %q, want %q", c.typ, c.notNull, c.array, got, c.want)
		}
	}
}

func TestGenerateBacktickSQL(t *testing.T) {
	const sql = "DELETE FROM `authors` WHERE `id` = ?"
	resp, err := generate(&plugin.GenerateRequest{Queries: []*plugin.Query{{
		Name: "DeleteAuthor", Cmd: ":exec", Text: sql,
		Params: []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}},
	}}})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	src := string(resp.GetFiles()[0].GetContents())
	f, err := parser.ParseFile(token.NewFileSet(), "", src, 0)
	if err != nil {
		t.Fatalf("generated source is not valid Go: %v\n%s", err, src)
	}
	if got := constValue(t, f, "deleteAuthorSQL"); got != sql {
		t.Errorf("deleteAuthorSQL = %q, want %q", got, sql)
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

// Rows are read into the row struct by column name, so a result with two
// columns of one name could fill only one field: generation fails, naming the
// query and the column, and asks for an alias.
func TestGenerateRejectsDuplicateResultColumns(t *testing.T) {
	req := &plugin.GenerateRequest{
		Queries: []*plugin.Query{
			{Name: "ListPairs", Cmd: ":many", Text: "SELECT a.id, b.id, a.name FROM a JOIN b ON b.a_id = a.id",
				Columns: []*plugin.Column{col("id", "bigint", true), col("id", "bigint", true), col("name", "text", true)}},
		},
	}
	_, err := generate(req)
	if err == nil {
		t.Fatal("generate succeeded with a duplicate result column")
	}
	for _, w := range []string{"ListPairs", `"id"`, "alias"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not mention %s", err, w)
		}
	}

	// One column read as a scalar is never ambiguous.
	req.Queries = []*plugin.Query{{Name: "One", Cmd: ":one", Text: "SELECT id FROM a",
		Columns: []*plugin.Column{col("id", "bigint", true)}}}
	if _, err := generate(req); err != nil {
		t.Errorf("single column: %v", err)
	}
}

// A sqlc command with no liteorm form (:batchexec, :copyfrom) fails generation,
// naming the query and the command.
func TestGenerateRejectsUnknownCommand(t *testing.T) {
	for _, cmd := range []string{":batchexec", ":copyfrom", ""} {
		_, err := generate(&plugin.GenerateRequest{Queries: []*plugin.Query{{Name: "Load", Cmd: cmd, Text: "INSERT INTO a (id) VALUES ($1)",
			Params: []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}}}}})
		want := `sqlc-gen-liteorm: gen: query "Load" has unknown command "` + strings.TrimPrefix(cmd, ":") + `"`
		if err == nil || err.Error() != want {
			t.Errorf("generate with command %q: err = %v, want %s", cmd, err, want)
		}
	}
}

// Malformed plugin_options fail generation, naming the problem.
func TestGenerateRejectsMalformedOptions(t *testing.T) {
	for opts, want := range map[string]string{
		`{"package":`:              "sqlc-gen-liteorm: plugin options: unexpected end of JSON input",
		`{"package":1}`:            "sqlc-gen-liteorm: plugin options: json: cannot unmarshal number into Go struct field options.package of type string",
		`{"pakage":"db"}`:          `sqlc-gen-liteorm: plugin options: json: unknown field "pakage"`,
		`["db"]`:                   "sqlc-gen-liteorm: plugin options: json: cannot unmarshal array into Go value of type main.options",
		`{"package":"db"} {"a":1}`: "sqlc-gen-liteorm: plugin options: trailing data after the JSON object",
	} {
		_, err := generate(&plugin.GenerateRequest{PluginOptions: []byte(opts)})
		if err == nil || err.Error() != want {
			t.Errorf("plugin_options %s: err = %v, want %s", opts, err, want)
		}
	}
	if _, err := generate(&plugin.GenerateRequest{PluginOptions: []byte(`{"package":"db","filename":"q.go"}`)}); err != nil {
		t.Errorf("well-formed options: %v", err)
	}
}

// Queries whose declarations would clash (GetUser and getUser share the SQL
// constant getUserSQL; a query named after another's row struct) fail
// generation instead of producing a file that does not compile.
func TestGenerateRejectsClashingQueryNames(t *testing.T) {
	two := []*plugin.Column{col("id", "bigint", true), col("name", "text", true)}
	for name, qs := range map[string][]*plugin.Query{
		"constant": {
			{Name: "GetUser", Cmd: ":exec", Text: "DELETE FROM a"},
			{Name: "getUser", Cmd: ":exec", Text: "DELETE FROM b"},
		},
		"row struct": {
			{Name: "GetUser", Cmd: ":one", Text: "SELECT id, name FROM a", Columns: two},
			{Name: "GetUserRow", Cmd: ":exec", Text: "DELETE FROM a"},
		},
		"keyword": {{Name: "type", Cmd: ":exec", Text: "DELETE FROM a"}},
	} {
		if _, err := generate(&plugin.GenerateRequest{Queries: qs}); err == nil {
			t.Errorf("%s: generate succeeded", name)
		}
	}
}

// A result column a struct tag can't name is an error naming the query, never a
// field that reads another column.
func TestGenerateRejectsUntaggableColumns(t *testing.T) {
	for _, name := range []string{"x,pk", "a`b", " a", "-"} {
		_, err := generate(&plugin.GenerateRequest{Queries: []*plugin.Query{{
			Name: "Odd", Cmd: ":many", Text: "SELECT 1",
			Columns: []*plugin.Column{col("id", "bigint", true), col(name, "text", true)},
		}}})
		if err == nil || !strings.Contains(err.Error(), strconv.Quote(name)) || !strings.Contains(err.Error(), "Odd") {
			t.Errorf("column %q: %v, want an error naming the query and the column", name, err)
		}
	}
}
