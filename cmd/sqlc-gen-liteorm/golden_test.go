package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// TestGenerateGolden pins the plugin's whole output for one request with every
// command, a row struct, scalar and array results, and nullable, time and
// unnamed parameters.
func TestGenerateGolden(t *testing.T) {
	array := col("tags", "text", true)
	array.IsArray = true
	resp, err := generate(&plugin.GenerateRequest{
		PluginOptions: []byte(`{"package":"store","filename":"q.go"}`),
		Queries: []*plugin.Query{
			{Name: "GetAuthor", Cmd: ":one", Text: "SELECT * FROM authors WHERE id = $1\n",
				Columns: []*plugin.Column{
					col("id", "bigint", true), col("small", "INT2", true), col("bio", "text", false),
					col("price", "numeric", true), col("born", "timestamptz", false), col("doc", "jsonb", false),
					col("odd", "tsvector", true), array,
				},
				Params: []*plugin.Parameter{{Number: 1, Column: col("id", "bigint", true)}}},
			{Name: "Names", Cmd: ":many", Text: "SELECT name FROM authors WHERE born > $1 AND x = $2",
				Columns: []*plugin.Column{col("name", "varchar", true)},
				Params:  []*plugin.Parameter{{Number: 1, Column: col("born_at", "date", true)}, {Number: 2}}},
			{Name: "Nothing", Cmd: ":one", Text: "SELECT"},
			{Name: "Del", Cmd: ":exec", Text: "DELETE FROM `authors`"},
			{Name: "DelRows", Cmd: ":execrows", Text: "DELETE FROM authors"},
			{Name: "DelResult", Cmd: ":execresult", Text: "DELETE FROM authors"},
			{Name: "Add", Cmd: ":execlastid", Text: "INSERT INTO authors (name) VALUES (?)",
				Params: []*plugin.Parameter{{Number: 1, Column: col("name", "text", true)}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := resp.GetFiles()[0]
	if f.GetName() != "q.go" {
		t.Errorf("file name = %q, want q.go", f.GetName())
	}
	path := filepath.Join("testdata", "query.golden")
	if *update {
		if err := os.WriteFile(path, f.GetContents(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.GetContents(), want) {
		t.Errorf("output differs from %s (run go test -update to accept)\n--- got ---\n%s\n--- want ---\n%s", path, f.GetContents(), want)
	}
}
