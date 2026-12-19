package dialect_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// dialectValues are the exported dialect values of internal/sqlgen; comparing a
// dialect against one of them is a branch on dialect identity.
var dialectValues = []string{"SQLite", "Postgres", "MySQL", "MSSQL", "MySQLWithoutFunctionalIndexes"}

// dialectNames are the names a branch on Dialect.Name would compare against.
func dialectNames() []string {
	names := []string{"mariadb", "sqlserver", "postgresql"}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		names = append(names, d.Name())
	}
	return names
}

// nameBranches reports every place in file that branches on a dialect's
// identity: a string literal equal to a dialect name anywhere but the result of
// a Name method (so d.Name() == "mssql", switch d.Name() { case "sqlite": },
// and a constant holding a name are all caught, while an error message that
// prints d.Name() is not), and a dialect value of internal/sqlgen used as an
// operand of == or != or as a switch case.
func nameBranches(fset *token.FileSet, file *ast.File, inSQLGen bool) []string {
	names := dialectNames()
	isDialectValue := func(e ast.Expr) bool {
		switch e := e.(type) {
		case *ast.SelectorExpr:
			x, ok := e.X.(*ast.Ident)
			return ok && x.Name == "sqlgen" && slices.Contains(dialectValues, e.Sel.Name)
		case *ast.Ident:
			return inSQLGen && slices.Contains(dialectValues, e.Name)
		}
		return false
	}
	var found []string
	report := func(n ast.Node, what string) {
		found = append(found, fset.Position(n.Pos()).String()+": "+what)
	}
	var inName []ast.Node // bodies of Name methods, where a name literal is the answer
	ast.Inspect(file, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name.Name == "Name" && fn.Type.Params.NumFields() == 0 && fn.Body != nil {
			inName = append(inName, fn.Body)
		}
		return true
	})
	within := func(n ast.Node) bool {
		return slices.ContainsFunc(inName, func(b ast.Node) bool { return n.Pos() >= b.Pos() && n.End() <= b.End() })
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if n.Kind != token.STRING || within(n) {
				break
			}
			if s, err := strconv.Unquote(n.Value); err == nil && slices.Contains(names, strings.ToLower(s)) {
				report(n, "dialect name literal "+n.Value)
			}
		case *ast.BinaryExpr:
			if (n.Op == token.EQL || n.Op == token.NEQ) && (isDialectValue(n.X) || isDialectValue(n.Y)) {
				report(n, "comparison with a dialect value")
			}
		case *ast.CaseClause:
			if slices.ContainsFunc(n.List, isDialectValue) {
				report(n, "switch case on a dialect value")
			}
		}
		return true
	})
	return found
}

// TestNoDialectNameBranches: the core module expresses every dialect
// difference as a Feature flag or a capability interface, never by testing
// which dialect it has.
func TestNoDialectNameBranches(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := 0
	err = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if path == root {
				return nil
			}
			if n := e.Name(); strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") || n == "testdata" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // another module
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		rel, _ := filepath.Rel(root, path)
		for _, b := range nameBranches(fset, f, filepath.Dir(rel) == filepath.Join("internal", "sqlgen")) {
			t.Errorf("%s: dialect differences go through Feature flags or capability interfaces", b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 20 {
		t.Fatalf("scanned only %d files under %s; the walk is broken", files, root)
	}
}

// TestNameBranchesDetector: the detector catches each way of branching on a
// dialect's identity and leaves an error message printing the name alone.
func TestNameBranchesDetector(t *testing.T) {
	const src = `package p

func a(d Dialect) string {
	if d.Name() == "mssql" {
		return "x"
	}
	switch d.Name() {
	case "sqlite", "postgres":
	}
	if d == sqlgen.MSSQL {
	}
	switch d {
	case sqlgen.MySQL:
	}
	return fmt.Sprintf("not supported on %s", d.Name())
}

const serverName = "MySQL"

func (sqliteDialect) Name() string { return "sqlite" }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := nameBranches(fset, f, false)
	var lines []int
	for _, g := range got {
		parts := strings.Split(g, ":")
		n, _ := strconv.Atoi(parts[1])
		lines = append(lines, n)
	}
	if want := []int{4, 8, 8, 10, 13, 18}; !slices.Equal(lines, want) {
		t.Errorf("flagged lines %v, want %v:\n%s", lines, want, strings.Join(got, "\n"))
	}
}
