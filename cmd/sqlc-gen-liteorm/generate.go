package main

import (
	"encoding/json"
	"fmt"
	"go/format"
	"strings"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
	"liteorm.org/gen"
)

// options are the plugin's per-codegen settings, passed by sqlc as JSON in the
// GenerateRequest's plugin_options.
type options struct {
	Package  string `json:"package"`
	Filename string `json:"filename"`
}

// generate turns a sqlc GenerateRequest (parsed + typed queries) into a single
// Go file of liteorm-runtime query functions. Because sqlc has already inferred
// each query's result columns and parameter types from the schema catalog, the
// output is fully typed — no annotations needed, complementing the
// annotation-based generator in the gen package.
func generate(req *plugin.GenerateRequest) (*plugin.GenerateResponse, error) {
	var opt options
	if len(req.GetPluginOptions()) > 0 {
		_ = json.Unmarshal(req.GetPluginOptions(), &opt)
	}
	pkg := opt.Package
	if pkg == "" {
		pkg = "db"
	}
	name := opt.Filename
	if name == "" {
		name = "query.liteorm.go"
	}

	src, err := emit(pkg, req.GetQueries())
	if err != nil {
		return nil, err
	}
	formatted, err := format.Source([]byte(src))
	if err != nil {
		return nil, fmt.Errorf("sqlc-gen-liteorm: formatting output: %w\n%s", err, src)
	}
	return &plugin.GenerateResponse{
		Files: []*plugin.File{{Name: name, Contents: formatted}},
	}, nil
}

func emit(pkg string, queries []*plugin.Query) (string, error) {
	var body strings.Builder
	needTime := false
	var emitted []gen.Query

	for _, q := range queries {
		cmd := gen.QueryCmd(strings.TrimPrefix(q.GetCmd(), ":")) // sqlc cmds are ":one"/":many"/…

		// Result type: a generated row struct for multi-column reads, a scalar
		// for one. A zero-column :one/:many is degenerate — treat it as :exec.
		result := ""
		if cmd == gen.CmdOne || cmd == gen.CmdMany {
			cols := q.GetColumns()
			switch len(cols) {
			case 0:
				cmd = gen.CmdExec
			case 1:
				result, needTime = goType(cols[0], needTime)
			default:
				if dup := duplicateColumn(cols); dup != "" {
					return "", fmt.Errorf("sqlc-gen-liteorm: query %s returns more than one column named %q; rows are read into the row struct by column name, so give each its own name with an alias (a.%s AS a_%s)", q.GetName(), dup, dup, dup)
				}
				rowName := q.GetName() + "Row"
				emitRowStruct(&body, rowName, cols, &needTime)
				result = rowName
			}
		}

		// Parameters → typed args; gen.EmitQuery makes their names unique.
		gq := gen.Query{Name: q.GetName(), Cmd: cmd, SQL: strings.TrimSpace(q.GetText()), Result: result}
		for i, p := range q.GetParams() {
			at, nt := goType(p.GetColumn(), needTime)
			needTime = nt
			gq.Args = append(gq.Args, gen.QueryArg{Name: argName(p, i), Type: at})
		}
		gen.EmitQuery(&body, gq)
		emitted = append(emitted, gq)
	}

	im := gen.ImportsFor(emitted)
	im.Time = im.Time || needTime // a row struct field may need it too
	var h strings.Builder
	gen.EmitHeader(&h, "sqlc-gen-liteorm", pkg, im)
	h.WriteString(body.String())
	return h.String(), nil
}

// duplicateColumn returns the first column name that occurs more than once in
// cols, or "" when every name is distinct.
func duplicateColumn(cols []*plugin.Column) string {
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.GetName()] {
			return c.GetName()
		}
		seen[c.GetName()] = true
	}
	return ""
}

// emitRowStruct writes the row struct for a multi-column read, whose column
// names are distinct. Each field is named after its column, made unique within
// the struct (UserID, UserID2, …) when two columns map to one Go name
// (user_id, "User_ID"), and tagged with the column name.
func emitRowStruct(b *strings.Builder, name string, cols []*plugin.Column, needTime *bool) {
	fmt.Fprintf(b, "type %s struct {\n", name)
	var fields gen.Idents
	for _, c := range cols {
		gt, nt := goType(c, *needTime)
		*needTime = nt
		fmt.Fprintf(b, "\t%s %s `db:%q`\n", fields.Unique(gen.GoName(c.GetName())), gt, c.GetName())
	}
	b.WriteString("}\n\n")
}

func argName(p *plugin.Parameter, i int) string {
	if c := p.GetColumn(); c != nil && c.GetName() != "" {
		return lowerCamel(c.GetName())
	}
	return fmt.Sprintf("arg%d", i+1)
}
