package gen

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// checkGolden compares got with testdata/<name>, or writes it under -update.
func checkGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs (run go test -update to accept)\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

// TestPortPackageGolden pins the porter's whole output for a package using
// every tag key and struct shape it handles: the rewritten sources and the
// notes, in order.
func TestPortPackageGolden(t *testing.T) {
	files := map[string][]byte{}
	for _, name := range []string{"base.go", "models.go"} {
		src, err := os.ReadFile(filepath.Join("testdata", "port", name+".in"))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = src
	}
	outs, notes, err := PortPackage(files)
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range outs {
		checkGolden(t, filepath.Join("port", name+".golden"), out)
	}
	var b bytes.Buffer
	for _, n := range notes {
		fmt.Fprintf(&b, "%s: %s\n", n.Pos, n.Message)
	}
	checkGolden(t, filepath.Join("port", "notes.golden"), b.Bytes())
}

// TestWriteGolden pins the generated files: every query command with a struct
// and a scalar result, and the column and model output with extra imports.
func TestWriteGolden(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "queries.sql"))
	if err != nil {
		t.Fatal(err)
	}
	queries, err := ParseQueries(string(src))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := WriteQueries(&b, "db", queries); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "queries.golden", b.Bytes())

	b.Reset()
	if err := WriteColumns(&b, "gen", FromType[genUser](), FromType[genCodecModel]()); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "columns.golden", b.Bytes())

	b.Reset()
	if err := WriteModels(&b, "models", Model{GoName: "Account", Table: "accounts", Fields: []Field{
		{"ID", "id", "int64"}, {"Name", "name", "string"},
	}}, Model{GoName: "Event", Table: "events", Fields: []Field{{"At", "at", "time.Time"}}}); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "models.golden", b.Bytes())
}
