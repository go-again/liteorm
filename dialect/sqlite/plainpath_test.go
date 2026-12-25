package sqlite_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"liteorm.org/dialect/sqlite"
)

// dirNames returns the names in dir.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// TestOpenPlainPathWithParameters: a plain path with parameters creates no file of that
// name. The error gives a URI that opens the file before the question mark and sets them.
func TestOpenPlainPathWithParameters(t *testing.T) {
	quoted := regexp.MustCompile(`use "([^"]*)"`)
	for _, c := range []struct {
		dsn, uri, file string
		pragmas        map[string]string
		unknown        string
	}{
		{"w.db?busy_timeout=10000&journal_mode=delete", "file:w.db?_busy_timeout=10000&_journal_mode=delete", "w.db", map[string]string{"busy_timeout": "10000", "journal_mode": "delete"}, ""},
		{"w.db?_pragma=busy_timeout(7000)&_pragma=foreign_keys(0)", "file:w.db?_pragma=busy_timeout(7000)&_pragma=foreign_keys(0)", "w.db", map[string]string{"busy_timeout": "7000", "foreign_keys": "0"}, ""},
		{"w.db?_loc=Europe/Berlin&_fk=0", "file:w.db?_loc=Europe/Berlin&_fk=0", "w.db", map[string]string{"foreign_keys": "0"}, ""},
		{"./a b%20#c.db?cache=private&synchronous=1", "file:./a b%2520%23c.db?cache=private&_synchronous=1", "a b%20#c.db", map[string]string{"synchronous": "1"}, ""},
		{"w.db?temp_store=2&busy_timeout=9", "file:w.db?_busy_timeout=9", "w.db", map[string]string{"busy_timeout": "9"}, "temp_store"},
		{"w.db?temp_store=2", "file:w.db", "w.db", map[string]string{"foreign_keys": "1"}, "temp_store"},
		{"dir?a=1/w.db?busy_timeout=9", "file:dir%3Fa=1/w.db?_busy_timeout=9", "dir?a=1/w.db", map[string]string{"busy_timeout": "9"}, ""},
		{":memory:?_pragma=busy_timeout(3)", "file::memory:?_pragma=busy_timeout(3)", "", map[string]string{"busy_timeout": "3"}, ""},
	} {
		t.Run(c.dsn, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if strings.HasPrefix(c.dsn, "dir") {
				if err := os.Mkdir("dir?a=1", 0o755); err != nil {
					t.Skip(err)
				}
			}
			before := len(dirNames(t, "."))
			db, err := sqlite.Open(t.Context(), c.dsn)
			if err == nil {
				_ = db.Close()
				t.Fatalf("opened; the directory has %q", dirNames(t, "."))
			}
			if n := dirNames(t, "."); len(n) != before {
				t.Errorf("the refused open left %q", n)
			}
			m := quoted.FindStringSubmatch(err.Error())
			if m == nil || m[1] != c.uri {
				t.Fatalf("%v\nwant the URI %s", err, c.uri)
			}
			if c.unknown != "" != strings.Contains(err.Error(), "leaves out") || !strings.Contains(err.Error(), c.unknown) {
				t.Errorf("%v, want it to name the unknown parameter %q", err, c.unknown)
			}
			got := openURI(t, m[1])
			for name, want := range c.pragmas {
				if v := pragmaText(t, got, name); v != want {
					t.Errorf("%s = %s from the URI of the error, want %s", name, v, want)
				}
			}
			if _, err := got.ExecContext(t.Context(), "CREATE TABLE t (n INTEGER)"); err != nil {
				t.Fatal(err)
			}
			if c.file != "" {
				if _, err := os.Stat(c.file); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// TestOpenPlainPathWithQuestionMark: a question mark that starts no parameter is part of a
// name, and the URI of the error reaches a file that has parameters in its name.
func TestOpenPlainPathWithQuestionMark(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("a?b=c", 0o755); err != nil {
		t.Skip(err)
	}
	for _, name := range []string{"what?.db", "a?b=c/w.db", "q?x.db", "?a=b"} {
		db := openURI(t, name)
		if _, err := db.ExecContext(t.Context(), "CREATE TABLE t (n INTEGER)"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(name); err != nil {
			t.Error(err)
		}
	}

	const name = "w.db?busy_timeout=1"
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := sqlite.Open(t.Context(), name)
	if err == nil {
		t.Fatal("opened")
	}
	const uri = "file:w.db%3Fbusy_timeout=1"
	if !strings.Contains(err.Error(), `whole name is "`+uri+`"`) {
		t.Fatalf("%v, want the URI of the file that has this name", err)
	}
	if _, err := openURI(t, uri).ExecContext(t.Context(), "CREATE TABLE t (n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(name); err != nil || fi.Size() == 0 {
		t.Errorf("the URI opened another file: %v, %v", fi, err)
	}
}

// TestOpenEncryptedPathWithParameters: the opener that takes the path of an encrypted database
// refuses parameters too, and creates nothing.
func TestOpenEncryptedPathWithParameters(t *testing.T) {
	name := filepath.Join(t.TempDir(), "w.db?_busy_timeout=1")
	if _, err := sqlite.OpenEncrypted(t.Context(), name, make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "OpenEncryptedConfig") {
		t.Errorf("%v, want an error that names OpenEncryptedConfig", err)
	}
	if n := dirNames(t, filepath.Dir(name)); len(n) != 0 {
		t.Errorf("the refused open left %q", n)
	}
}
