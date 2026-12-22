package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	opt, err := parseOptions(req.GetPluginOptions())
	if err != nil {
		return nil, err
	}
	pkg := opt.Package
	if pkg == "" {
		pkg = "db"
	}
	name := opt.Filename
	if name == "" {
		name = "query.liteorm.go"
	}

	var out bytes.Buffer
	if err := emit(&out, pkg, req.GetQueries()); err != nil {
		return nil, err
	}
	return &plugin.GenerateResponse{
		Files: []*plugin.File{{Name: name, Contents: out.Bytes()}},
	}, nil
}

// parseOptions decodes plugin_options: one JSON object with only the keys
// package and filename. Malformed JSON, a value of the wrong type, an unknown
// key and data after the object are errors; empty options are the defaults.
func parseOptions(raw []byte) (options, error) {
	var opt options
	if len(bytes.TrimSpace(raw)) == 0 {
		return opt, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&opt); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return opt, errors.New("sqlc-gen-liteorm: plugin options: unexpected end of JSON input")
		}
		return opt, fmt.Errorf("sqlc-gen-liteorm: plugin options: %w", err)
	}
	if dec.More() {
		return opt, errors.New("sqlc-gen-liteorm: plugin options: trailing data after the JSON object")
	}
	return opt, nil
}

// emit writes the file for queries to w: each query's row struct, if it needs
// one, its SQL constant and its function.
func emit(w io.Writer, pkg string, queries []*plugin.Query) error {
	var body strings.Builder
	out := make([]gen.Query, 0, len(queries))
	var rowTypes []string // Go types of the row struct fields
	for _, q := range queries {
		cmd, result, fields, err := resultFor(q)
		if err != nil {
			return err
		}
		if len(fields) > 0 {
			emitRowStruct(&body, result, fields)
			for _, f := range fields {
				rowTypes = append(rowTypes, f.GoType)
			}
		}
		gq := gen.Query{Name: q.GetName(), Cmd: cmd, SQL: strings.TrimSpace(q.GetText()), Result: result, Args: argsFor(q)}
		if err := gen.EmitQuery(&body, gq); err != nil {
			return fmt.Errorf("sqlc-gen-liteorm: %w", err)
		}
		out = append(out, gq)
	}

	im := gen.ImportsFor(out)
	for _, t := range rowTypes {
		im.AddType(t)
	}
	if err := gen.WriteFile(w, "sqlc-gen-liteorm", pkg, im, body.String()); err != nil {
		return fmt.Errorf("sqlc-gen-liteorm: %w", err)
	}
	return nil
}

// resultFor returns the command and Go result type of q, whose sqlc command is
// ":one", ":many", …. A read of one column returns a scalar; one of several
// returns the row struct <Name>Row, whose fields are returned with it. A read of
// no columns is an exec.
func resultFor(q *plugin.Query) (cmd gen.QueryCmd, result string, fields []gen.Field, err error) {
	cmd = gen.QueryCmd(strings.TrimPrefix(q.GetCmd(), ":"))
	if cmd != gen.CmdOne && cmd != gen.CmdMany {
		return cmd, "", nil, nil
	}
	cols := q.GetColumns()
	switch len(cols) {
	case 0:
		return gen.CmdExec, "", nil, nil
	case 1:
		return cmd, goType(cols[0]), nil, nil
	}
	if dup := duplicateColumn(cols); dup != "" {
		return "", "", nil, fmt.Errorf("sqlc-gen-liteorm: query %s returns more than one column named %q; rows are read into the row struct by column name, so give each its own name with an alias (a.%s AS a_%s)", q.GetName(), dup, dup, dup)
	}
	for _, c := range cols {
		if name := c.GetName(); strings.ContainsAny(name, ",`") || strings.TrimSpace(name) != name || name == "-" {
			return "", "", nil, fmt.Errorf("sqlc-gen-liteorm: query %s returns a column named %q, which a struct tag can't name; rename it with an alias", q.GetName(), name)
		}
	}
	return cmd, q.GetName() + "Row", rowFields(cols), nil
}

// argsFor returns the typed parameters of q, named after their columns;
// gen.EmitQuery makes the names unique.
func argsFor(q *plugin.Query) []gen.QueryArg {
	var args []gen.QueryArg
	for i, p := range q.GetParams() {
		args = append(args, gen.QueryArg{Name: argName(p, i), Type: goType(p.GetColumn())})
	}
	return args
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

// rowFields returns the fields of the row struct for a read of cols, whose
// names are distinct. Each field is named after its column, made unique within
// the struct (UserID, UserID2, …) when two columns map to one Go name (user_id,
// "User_ID").
func rowFields(cols []*plugin.Column) []gen.Field {
	fields := make([]gen.Field, len(cols))
	var names gen.Idents
	for i, c := range cols {
		fields[i] = gen.Field{GoName: names.Unique(gen.GoName(c.GetName())), Column: c.GetName(), GoType: goType(c)}
	}
	return fields
}

// emitRowStruct writes the row struct name, each field tagged with its column.
func emitRowStruct(b *strings.Builder, name string, fields []gen.Field) {
	fmt.Fprintf(b, "type %s struct {\n", name)
	for _, f := range fields {
		fmt.Fprintf(b, "\t%s %s `db:%q`\n", f.GoName, f.GoType, f.Column)
	}
	b.WriteString("}\n\n")
}

func argName(p *plugin.Parameter, i int) string {
	if c := p.GetColumn(); c != nil && c.GetName() != "" {
		return lowerCamel(c.GetName())
	}
	return fmt.Sprintf("arg%d", i+1)
}
