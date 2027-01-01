package liteorm

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// expectedErrPrefix is the prefix every error message created in a file of
// package pkg under dir must carry: the command name for package main,
// "liteorm" for the root package and for any internal/ package (users never see
// internal package names), and the Go package name otherwise.
func expectedErrPrefix(dir, pkg string) string {
	switch {
	case pkg == "main":
		return filepath.Base(dir)
	case slices.Contains(strings.Split(filepath.ToSlash(dir), "/"), "internal"):
		return "liteorm"
	}
	return pkg
}

// errLiteral returns the string literal that starts the message of an
// errors.New or fmt.Errorf call, or false when call is neither or its first
// argument does not start with a literal.
func errLiteral(call *ast.CallExpr) (*ast.BasicLit, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return nil, false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil, false
	}
	if fn := x.Name + "." + sel.Sel.Name; fn != "errors.New" && fn != "fmt.Errorf" {
		return nil, false
	}
	arg := call.Args[0]
	for {
		bin, ok := arg.(*ast.BinaryExpr)
		if !ok || bin.Op != token.ADD {
			break
		}
		arg = bin.X
	}
	lit, ok := arg.(*ast.BasicLit)
	return lit, ok && lit.Kind == token.STRING
}

// wrappedDetails are the declarations whose errors are details: every caller
// wraps them in an error that carries the prefix and the context (field, file,
// index), so the detail itself carries neither. Keys are file:declaration.
var wrappedDetails = map[string]bool{
	"internal/scan/tagcheck.go:plan.refuse":      true, // wrapped as "liteorm: %w" and "orm: %w"
	"internal/scan/tagcheck.go:plan.checkColumn": true, // wrapped by plan.refuse as "model M: %w"
	"internal/scan/tagcheck.go:UnknownOption":    true, // wrapped by plan.refuse as "model M: %w", and as "orm: model M: %w"
	"internal/scan/tagcheck.go:checkColumnTag":   true,
	"internal/scan/tagcheck.go:plan.checkPart":   true,
	"internal/scan/tags.go:checkDBOptions":       true, // via ResolveColumn, wrapped as "liteorm: model M: %w" and "orm: model M: %w"
	"internal/scan/zone.go:columnZone":           true, // via ResolveModelColumn, wrapped as "liteorm: model M: %w"
	"internal/scan/tags.go:ormColumnName":        true,
	"internal/scan/sqltype.go:convertInto":       true, // wrapped by ColumnField.Encode as "liteorm: encode column ...: %w"
	"internal/scan/defaults.go:SettleZeros":      true, // wrapped by the inserts of both front-ends
	"internal/scan/scan.go:unregisteredErr":      true, // wrapped by EncodeValues and lateCodec.Decode
	"internal/sqlgen/fragment.go:ErrFewMarkers":  true, // wrapped as "liteorm: ... has %w: <SQL>"
	"migrate/migrate.go:Migrator.lockLedger":     true, // wrapped by stepError as "migrate: <step>: %w"
	"migrate/migrate.go:Migrator.movedTo":        true,
	"migrate/migrate.go:toBool":                  true, // wrapped by Version as "migrate: column ... of ledger table ...: %w"
	"migrate/migrate.go:parseFlag":               true,
	"migrate/gomigrate.go:GoMigrator.Forget":     true, // wrapped as "migrate: forget <name>: %w"
	"migrate/gomigrate.go:GoMigrator.run":        true, // wrapped by Up as "migrate: Go migration <name>: %w"
	"migrate/gomigrate.go:GoMigrator.noTables":   true,
	"migrate/gomigrate.go:GoMigrator.history":    true, // wrapped by every method as "migrate: ...: %w"
	"migrate/gomigrate.go:GoMigrator.add":        true,
	"migrate/gomigrate.go:GoMigrator.remove":     true,
	"migrate/gomigrate.go:errLockHeld":           true,
	"migrate/gomigrate.go:errOneConnection":      true,
	"migrate/source.go:errLateNoTx":              true, // wrapped as "migrate: <file>: %w"
	"migrate/source.go:errPreambleSQL":           true,
	"migrate/source.go:parseDirective":           true,
	"migrate/split.go:errNoStatementEnd":         true,
	"migrate/split.go:errStrayStatementEnd":      true,
	"orm/association.go:assignKey":               true, // wrapped as "orm: Append on T.Rel: field F: %w"
	"orm/lob.go:parseByteSize":                   true, // wrapped as "orm: LOB field F: bad ... %q: %w"
	"orm/lob.go:parseCompression":                true,
	"internal/scan/taglist.go:ParseFlag":         true, // wrapped as "orm: LOB field F: bad dedup value %q: %w" and "orm: field F fts tag k=v: %w"
	"orm/schema.go:readFieldMeta":                true, // wrapped as "orm: model M: %w"
	"orm/schema.go:resolveAutoTimes":             true,
	"internal/scan/options.go:ParseAutoTime":     true, // wrapped by checkColumnTag as "field F: O: %w"
	"internal/scan/options.go:ConstraintActions": true, // wrapped as "orm: Owner.Field: %w"
	"orm/foreignkey.go:Relation.readConstraint":  true, // likewise
	"orm/search.go:parseMetric":                  true, // wrapped as "orm: field F: %w"
	"orm/search.go:parseSyncMode":                true,
	"internal/relkey/relkey.go:Relation.errf":    true, // wrapped as "orm: %w"
	"internal/relkey/relkey.go:errAmbiguous":     true, // wrapped as "orm: Owner.Field (kind Target): %w on T"
}

// declName names a top-level declaration: Recv.Method, Func, or the first name
// of a var or const spec.
func declName(d ast.Decl) []string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return []string{d.Name.Name}
		}
		t := d.Recv.List[0].Type
		if st, ok := t.(*ast.StarExpr); ok {
			t = st.X
		}
		if id, ok := t.(*ast.Ident); ok {
			return []string{id.Name + "." + d.Name.Name}
		}
		return []string{d.Name.Name}
	case *ast.GenDecl:
		var names []string
		for _, sp := range d.Specs {
			if vs, ok := sp.(*ast.ValueSpec); ok {
				names = append(names, vs.Names[0].Name)
			}
		}
		return names
	}
	return nil
}

// errPrefixViolations reports every error message in file that does not start
// with want followed by a colon, or that ends in a period. A message that
// starts with a verb wraps an already-prefixed error and is allowed, as is an
// unprefixed message in a declaration listed in wrappedDetails.
// Every wrappedDetails key found in file is added to seen.
func errPrefixViolations(fset *token.FileSet, path string, file *ast.File, want string, seen map[string]bool) []string {
	var found []string
	for _, decl := range file.Decls {
		detail := false
		for _, n := range declName(decl) {
			if key := filepath.ToSlash(path) + ":" + n; wrappedDetails[key] {
				detail, seen[key] = true, true
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			lit, ok := errLiteral(call)
			if !ok {
				return true
			}
			msg, err := strconv.Unquote(lit.Value)
			if err != nil || strings.HasPrefix(msg, "%") {
				return true
			}
			pos := fset.Position(lit.Pos()).String()
			switch {
			case !detail && !strings.HasPrefix(msg, want+": "):
				found = append(found, pos+": want prefix "+strconv.Quote(want+": ")+", got "+lit.Value)
			case strings.HasSuffix(msg, "."):
				found = append(found, pos+": message ends in a period: "+lit.Value)
			}
			return true
		})
	}
	return found
}

// TestErrorPrefixes enforces the error-prefix rule across every module of the
// workspace: an error created in a public package starts with its Go package
// name, one created in an internal package or the root package starts with
// "liteorm", and one created in a command starts with the command name.
// Examples, the conformance suite, test files and test data are exempt.
func TestErrorPrefixes(t *testing.T) {
	fset := token.NewFileSet()
	var found []string
	seen := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != "." && (strings.HasPrefix(name, ".") || name == "testdata" || name == "examples" || name == "conformance" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		found = append(found, errPrefixViolations(fset, path, file, expectedErrPrefix(filepath.Dir(path), file.Name.Name), seen)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range wrappedDetails {
		if !seen[key] {
			found = append(found, "wrappedDetails names "+key+", which no longer exists")
		}
	}
	if len(found) > 0 {
		t.Errorf("%d error messages break the prefix rule:\n%s", len(found), strings.Join(found, "\n"))
	}
}

// TestErrorPrefixGuard checks the guard itself on a small source.
func TestErrorPrefixGuard(t *testing.T) {
	const src = `package orm
import ("errors"; "fmt")
var (
	_ = errors.New("orm: ok")
	_ = fmt.Errorf("%w: wrapped", errX)
	_ = fmt.Errorf("orm: " + "joined %d", 1)
	_ = errors.New("liteorm/orm: bad prefix")
	_ = errors.New("bare")
	_ = errors.New("orm: Repo.Get names an API")
	_ = errors.New("orm: trailing period.")
	_ = fmt.Errorf("query: wrong package")
)`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := errPrefixViolations(fset, "x.go", file, "orm", map[string]bool{}); len(got) != 4 {
		t.Errorf("violations = %d, want 4:\n%s", len(got), strings.Join(got, "\n"))
	}
	for dir, want := range map[string]string{
		"cmd/sqlc-gen-liteorm|main":   "sqlc-gen-liteorm",
		"internal/sqlgen|sqlgen":      "liteorm",
		"dialect/sqlite/internal/x|x": "liteorm",
		"dialect/sqlite/lob|lob":      "lob",
		".|liteorm":                   "liteorm",
		"dialect/sqlite/vault|vault":  "vault",
	} {
		d, pkg, _ := strings.Cut(dir, "|")
		if got := expectedErrPrefix(d, pkg); got != want {
			t.Errorf("expectedErrPrefix(%q, %q) = %q, want %q", d, pkg, got, want)
		}
	}
}
