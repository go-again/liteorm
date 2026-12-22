package gen

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// This file holds the codegen mechanics shared between liteorm's own annotated-SQL
// generator (queries.go) and the sqlc-gen-liteorm plugin: the file header, the
// SQL constant and per-verb function of each query, parameter naming, the
// import decision, scalar detection, and identifier casing. The two generators
// differ only in how they obtain a query's result type and parameters
// (annotations vs sqlc's typed catalog) — the emitted shape is identical, so it
// lives here once. The schema→models mode (gen.go) shares the file header and
// import block.

// basicTypes are the predeclared Go types that map to a single column.
var basicTypes = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"byte": true, "rune": true, "float32": true, "float64": true,
	"string": true, "bool": true,
}

// isScalar reports whether result is scanned directly from a single column (a
// basic type, time.Time, any, a slice, or a pointer to one) rather than mapped
// into a row struct, which is what query.Raw expects.
func isScalar(result string) bool {
	t := strings.TrimPrefix(result, "*")
	switch t {
	case "time.Time", "any", "uintptr":
		return true
	}
	return basicTypes[t] || strings.HasPrefix(t, "[]")
}

// needsQueryImport reports whether a query needs the liteorm.org/query import:
// only struct-returning :one/:many do (scalars scan directly, exec uses the
// session). Getting this right is what keeps an all-scalar file compilable.
func needsQueryImport(cmd QueryCmd, result string) bool {
	return (cmd == CmdOne || cmd == CmdMany) && !isScalar(result)
}

// Imports is the set of packages a generated file imports. The zero value is
// an empty set.
type Imports struct {
	paths map[string]bool
}

// Add adds packages by import path. The root package liteorm.org is imported
// under the name liteorm.
func (im *Imports) Add(paths ...string) {
	if im.paths == nil {
		im.paths = map[string]bool{}
	}
	for _, p := range paths {
		im.paths[p] = true
	}
}

// timeRef matches a reference to the time package in a Go type expression.
var timeRef = regexp.MustCompile(`\btime\.`)

// AddType adds the time package when goType, a Go type expression, names it.
func (im *Imports) AddType(goType string) {
	if timeRef.MatchString(goType) {
		im.Add("time")
	}
}

// The packages of the runtime a generated file imports, listed after the others.
const (
	runtimePath = "liteorm.org"
	queryPath   = "liteorm.org/query"
)

// ImportsFor returns the imports of a query file holding the functions
// [EmitQuery] writes for queries; none for no queries. A generator that writes
// other declarations (a row struct with a time.Time field, say) adds what those
// need.
func ImportsFor(queries []Query) Imports {
	var im Imports
	if len(queries) > 0 {
		im.Add("context", runtimePath)
	}
	for _, q := range queries {
		if q.Cmd == CmdExecLastID {
			im.Add("errors")
		}
		if needsQueryImport(q.Cmd, q.Result) {
			im.Add(queryPath)
		}
		im.AddType(q.Result)
		for _, a := range q.Args {
			im.AddType(a.Type)
		}
	}
	return im
}

// WriteFile writes a generated Go file to w: the generated-code banner naming
// generator, the package clause, the import block, then body, the declarations.
// The whole is gofmt'ed, and nothing is written when it doesn't parse or when
// it declares a name twice at package level (an import name included), which
// would not compile.
func WriteFile(w io.Writer, generator, pkg string, im Imports, body string) error {
	src := fileHeader(generator, pkg, im) + body
	formatted, err := format.Source([]byte(src))
	if err != nil {
		return fmt.Errorf("gen: formatting generated source: %w\n--- source ---\n%s", err, src)
	}
	if name := redeclared(formatted); name != "" {
		return fmt.Errorf("gen: generated source declares %s more than once", name)
	}
	_, err = w.Write(formatted)
	return err
}

// redeclared returns the first name src, a Go file that parses, declares twice
// in its package and file scope (imports, types, functions, constants and
// variables; methods are not in that scope), or "".
func redeclared(src []byte) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return ""
	}
	seen := map[string]bool{}
	var dup string
	declare := func(name string) {
		if name != "_" && dup == "" {
			if seen[name] {
				dup = name
			}
			seen[name] = true
		}
	}
	for _, im := range f.Imports {
		name := path.Base(strings.Trim(im.Path.Value, `"`))
		if im.Name != nil {
			name = im.Name.Name
		}
		declare(name)
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				declare(d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					declare(sp.Name.Name)
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						declare(n.Name)
					}
				}
			}
		}
	}
	return dup
}

// fileHeader returns everything WriteFile writes before the body.
func fileHeader(generator, pkg string, im Imports) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by %s. DO NOT EDIT.\n\n", generator)
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	if len(im.paths) == 0 {
		return b.String()
	}
	b.WriteString("import (\n")
	for _, p := range slices.Sorted(maps.Keys(im.paths)) {
		if p != runtimePath && p != queryPath {
			fmt.Fprintf(&b, "\t%q\n", p)
		}
	}
	b.WriteString("\n")
	if im.paths[runtimePath] {
		fmt.Fprintf(&b, "\tliteorm %q\n", runtimePath)
	}
	if im.paths[queryPath] {
		fmt.Fprintf(&b, "\t%q\n", queryPath)
	}
	b.WriteString(")\n\n")
	return b.String()
}

// EmitQuery writes the SQL constant and the function for q into b. The
// function takes ctx context.Context and sess liteorm.Session, then one
// parameter per q.Args entry in order. Parameter names are made unique: a name
// that repeats an earlier one, or that the function would otherwise shadow (a
// local or other identifier its body uses, ctx, sess, or a package the file
// imports), gets a numeric suffix (id, id2, …), and a Go keyword gets a
// trailing underscore. The SQL is a raw string literal unless it cannot be
// one (it holds a backtick, say), in which case it is an interpreted literal.
//
// A q.Cmd that is none of the QueryCmd constants is an error, and so is a
// q.Name that cannot name the function: not a Go identifier (a keyword, a
// leading digit, the blank _) or the name of a package a query file imports
// (context, errors, time, liteorm, query). Nothing is written then.
func EmitQuery(b *strings.Builder, q Query) error {
	if !q.Cmd.valid() {
		return fmt.Errorf("gen: query %q has unknown command %q", q.Name, q.Cmd)
	}
	if err := checkQueryName(q.Name); err != nil {
		return err
	}
	constName := queryConstName(q.Name)
	fmt.Fprintf(b, "const %s = %s\n\n", constName, sqlLiteral(q.SQL))

	names := paramIdents(q, constName)
	var params, callArgs strings.Builder
	params.WriteString(fixedParams)
	for _, a := range q.Args {
		n := names.Unique(a.Name)
		fmt.Fprintf(&params, ", %s %s", n, a.Type)
		callArgs.WriteString(", ")
		callArgs.WriteString(n)
	}
	emitFunc(b, q.Name, q.Cmd, constName, q.Result, params.String(), callArgs.String())
	return nil
}

// checkQueryName reports a query name that cannot name its function (see
// EmitQuery).
func checkQueryName(name string) error {
	switch {
	case !token.IsIdentifier(name) || name == "_":
		return fmt.Errorf("gen: query name %q is not a valid Go identifier", name)
	case slices.Contains(importNames(), name):
		return fmt.Errorf("gen: query name %q is the name of a package the generated file imports", name)
	}
	return nil
}

// queryConstName is the name of the SQL constant EmitQuery declares for the
// query called name.
func queryConstName(name string) string { return lowerFirst(name) + "SQL" }

// fixedParams are the leading parameters of every generated query function.
const fixedParams = "ctx context.Context, sess liteorm.Session"

// sqlLiteral returns sql as a Go string literal: a raw string when it can hold
// sql unchanged, otherwise an interpreted one. A raw string cannot hold a
// backtick, drops carriage returns, and like all Go source cannot hold NUL, a
// byte order mark or invalid UTF-8.
func sqlLiteral(sql string) string {
	if strings.ContainsAny(sql, "`\r\x00\uFEFF") || !utf8.ValidString(sql) {
		return strconv.Quote(sql)
	}
	return "`" + sql + "`"
}

// paramIdents returns the identifier set for q's parameters, seeded with every
// name they must not take: each identifier the function EmitQuery writes for q
// uses (its fixed parameters, locals, the SQL constant, the result type,
// builtins), found by emitting and parsing that function with no further
// parameters, and the names of every package a query file may import.
func paramIdents(q Query, constName string) *Idents {
	var fn strings.Builder
	fn.WriteString("package p\n\n")
	emitFunc(&fn, q.Name, q.Cmd, constName, q.Result, fixedParams, "")
	names := &Idents{}
	names.reserve("_")
	names.reserve(importNames()...)
	if f, err := parser.ParseFile(token.NewFileSet(), "", fn.String(), parser.SkipObjectResolution); err == nil {
		names.reserve(usedIdents(f)...)
	}
	return names
}

// importNames returns the names by which a query file refers to the packages
// ImportsFor may import, read from a header with all of them.
var importNames = sync.OnceValue(func() []string {
	var im Imports
	im.Add("context", "errors", "time", runtimePath, queryPath)
	f, err := parser.ParseFile(token.NewFileSet(), "", fileHeader("gen", "p", im), parser.ImportsOnly)
	if err != nil {
		panic("gen: query file header does not parse: " + err.Error())
	}
	var out []string
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := path.Base(p)
		if im.Name != nil {
			name = im.Name.Name
		}
		out = append(out, name)
	}
	return out
})

// usedIdents returns every identifier in f except the selected names of
// selector expressions (the Scan of rows.Scan), which cannot clash with a
// parameter.
func usedIdents(f *ast.File) []string {
	sel := map[*ast.Ident]bool{}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			sel[x.Sel] = true
		case *ast.Ident:
			if !sel[x] && x.Name != "p" {
				out = append(out, x.Name)
			}
		}
		return true
	})
	return out
}

// Idents hands out Go identifiers that are unique within one scope of
// generated code, such as the parameters of a function or the fields of a
// struct. The zero value is an empty scope.
type Idents struct {
	taken map[string]bool
}

// Unique returns base, a valid Go identifier, made unique in the scope and
// records it as taken: a Go keyword gets a trailing underscore (type_), and a
// name already taken gets the smallest numeric suffix from 2 that is free (id,
// id2, id3, …). The result depends only on base and the names taken before.
func (s *Idents) Unique(base string) string {
	if token.IsKeyword(base) {
		base += "_"
	}
	name := base
	for n := 2; s.taken[name]; n++ {
		name = base + strconv.Itoa(n)
	}
	s.reserve(name)
	return name
}

// reserve marks names as taken without handing them out.
func (s *Idents) reserve(names ...string) {
	if s.taken == nil {
		s.taken = map[string]bool{}
	}
	for _, n := range names {
		s.taken[n] = true
	}
}

// emitFunc writes the function for one query into b. params is the full
// parameter list (fixedParams and the query's own) and callArgs is the
// leading-comma argument list passed to the SQL call. cmd must be valid.
func emitFunc(b *strings.Builder, name string, cmd QueryCmd, constName, result, params, callArgs string) {
	switch cmd {
	case CmdMany:
		fmt.Fprintf(b, "func %s(%s) ([]%s, error) {\n", name, params, result)
		if isScalar(result) {
			fmt.Fprintf(b, "\trows, err := sess.QueryContext(ctx, %s%s)\n", constName, callArgs)
			b.WriteString("\tif err != nil {\n\t\treturn nil, err\n\t}\n\tdefer func() { _ = rows.Close() }()\n")
			fmt.Fprintf(b, "\tvar out []%s\n\tfor rows.Next() {\n\t\tvar v %s\n", result, result)
			b.WriteString("\t\tif err := rows.Scan(&v); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t\tout = append(out, v)\n\t}\n\treturn out, rows.Err()\n}\n\n")
		} else {
			fmt.Fprintf(b, "\treturn query.Raw[%s](ctx, sess, %s%s)\n}\n\n", result, constName, callArgs)
		}
	case CmdOne:
		fmt.Fprintf(b, "func %s(%s) (%s, error) {\n\tvar zero %s\n", name, params, result, result)
		if isScalar(result) {
			fmt.Fprintf(b, "\trows, err := sess.QueryContext(ctx, %s%s)\n", constName, callArgs)
			b.WriteString("\tif err != nil {\n\t\treturn zero, err\n\t}\n\tdefer func() { _ = rows.Close() }()\n")
			b.WriteString("\tif !rows.Next() {\n\t\tif err := rows.Err(); err != nil {\n\t\t\treturn zero, err\n\t\t}\n\t\treturn zero, liteorm.ErrNoRows\n\t}\n")
			b.WriteString("\tif err := rows.Scan(&zero); err != nil {\n\t\treturn zero, err\n\t}\n\treturn zero, nil\n}\n\n")
		} else {
			fmt.Fprintf(b, "\trows, err := query.Raw[%s](ctx, sess, %s%s)\n", result, constName, callArgs)
			b.WriteString("\tif err != nil {\n\t\treturn zero, err\n\t}\n\tif len(rows) == 0 {\n\t\treturn zero, liteorm.ErrNoRows\n\t}\n\treturn rows[0], nil\n}\n\n")
		}
	case CmdExecRows:
		fmt.Fprintf(b, "func %s(%s) (int64, error) {\n\tres, err := sess.ExecContext(ctx, %s%s)\n", name, params, constName, callArgs)
		b.WriteString("\tif err != nil {\n\t\treturn 0, err\n\t}\n\treturn res.RowsAffected(), nil\n}\n\n")
	case CmdExecResult:
		fmt.Fprintf(b, "func %s(%s) (liteorm.Result, error) {\n\treturn sess.ExecContext(ctx, %s%s)\n}\n\n", name, params, constName, callArgs)
	case CmdExecLastID:
		fmt.Fprintf(b, "func %s(%s) (int64, error) {\n\tres, err := sess.ExecContext(ctx, %s%s)\n", name, params, constName, callArgs)
		b.WriteString("\tif err != nil {\n\t\treturn 0, err\n\t}\n\tli, ok := res.(liteorm.LastInsertIder)\n\tif !ok {\n\t\treturn 0, errors.New(\"liteorm: backend does not report LastInsertId\")\n\t}\n\treturn li.LastInsertId()\n}\n\n")
	case CmdExec:
		fmt.Fprintf(b, "func %s(%s) error {\n\t_, err := sess.ExecContext(ctx, %s%s)\n\treturn err\n}\n\n", name, params, constName, callArgs)
	}
}

// lowerFirst lowercases the first letter of s.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// Initialism upper-cases a known initialism segment, else title-cases it: its
// first letter upper-cased, the rest lower-cased (any letter, not only ASCII).
func Initialism(p string) string {
	switch strings.ToUpper(p) {
	case "ID", "URL", "API", "UUID", "SQL", "DB", "JSON", "HTTP", "IP":
		return strings.ToUpper(p)
	}
	if p == "" {
		return p
	}
	r, n := utf8.DecodeRuneInString(p)
	return string(unicode.ToUpper(r)) + strings.ToLower(p[n:])
}

// nameWords splits a column or table name into the words of a Go identifier: the
// runs of letters and digits, any character that is neither (_, space, ., -, $,
// /, an invalid byte) separating them.
func nameWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// GoName converts a column or table name to an exported Go identifier: its
// words (see below) title-cased and joined, with common initialisms upper-cased
// ("user_id" → "UserID", "first-name" → "FirstName"). Every character that is
// not a letter or digit separates words, and letters keep their script
// ("éclat" → "Éclat"). A result that does not start with an upper-case letter,
// such as one starting with a digit or with a letter that has no case, gets the
// prefix "Col" ("2fa" → "Col2fa"), and an empty one is "Col".
func GoName(s string) string {
	var b strings.Builder
	for _, p := range nameWords(s) {
		b.WriteString(Initialism(p))
	}
	name := b.String()
	if r, _ := utf8.DecodeRuneInString(name); !unicode.IsUpper(r) {
		name = "Col" + name
	}
	return name
}
