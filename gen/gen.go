// Package gen is liteorm's code generator. It has four modes:
//
//   - FromType[T] + WriteColumns — reflect over an existing Go model (the struct
//     stays the source of truth) and emit a typed <Model>Columns variable: a
//     struct with one query.Column[V] field per column, so predicates get
//     compile-time column safety on top of the runtime-validated query.Col:
//
//     query.Select[User](db).Filter(UserColumns.Name.Eq("alice"))
//
//   - FromDB + WriteModels — introspect a live database (via
//     orm.IntrospectColumns) and emit the model struct, its TableName method and
//     the <Model>Columns variable for tables that have no Go type yet.
//
//   - ParseQueries + WriteQueries — read sqlc-style annotated SQL
//     (-- name: X :cmd) and emit typed Go functions over the liteorm runtime;
//     result and argument types come from -- liteorm:result / -- liteorm:arg
//     directives, because this mode does not parse SQL.
//
//   - PortSource / PortPackage — rewrite gorm:"..." struct tags on Go source to
//     native orm:"..." tags.
//
// gen is a library, driven from a go:generate program: FromDB takes a
// liteorm.Session, so the caller wires the backend and gen stays driver-free.
// The sqlc-gen-liteorm process plugin emits the same query functions with types
// inferred by sqlc's SQL parser.
package gen

import (
	"context"
	"fmt"
	"go/format"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/orm"
)

// Field is a column to generate (Go name, db column, the V for Column[V]).
type Field struct {
	GoName string
	Column string
	GoType string
}

// Model is a table's generated shape.
type Model struct {
	GoName string
	Table  string
	Fields []Field

	// imports are the import paths of the packages its field types name, keyed
	// by package name, recorded by FromType.
	imports map[string]string
}

// FromType derives a Model from an existing Go struct via reflection and the
// shared liteorm tag resolver. Pointer/sql.NullX field types map to their base.
// A field of any other non-scalar type — a map, slice, array or struct,
// typically a codec field — gets its Go type expression: map[string]any,
// []string, Address, url.URL. A type from another package is qualified by its
// package name and imported by the emitted code, and one from the model's own
// package is left unqualified when the output package has that package's name
// (WriteColumns into the model's package). A field whose type has no such
// expression (an anonymous struct, an instantiated generic type, a channel or
// function) is skipped.
func FromType[T any]() Model {
	t := reflect.TypeFor[T]()
	m := Model{GoName: t.Name(), Table: scan.TableNameOf(t)}
	walkFields(t, "", &m)
	return m
}

func walkFields(t reflect.Type, colPrefix string, m *Model) {
	for i := range t.NumField() {
		sf := t.Field(i)
		if !scan.Flattened(sf) {
			continue
		}
		if ep, emb := scan.EmbeddedInfo(sf); emb {
			et := sf.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			walkFields(et, colPrefix+ep, m)
			continue
		}
		if scan.IsRelationField(sf) {
			continue
		}
		// FromType has no error path; a misshaped tag is reported when the model
		// is used through orm or query.
		ci, err := scan.ResolveColumn(sf)
		if err != nil || ci.Skip {
			continue
		}
		goType, ok := fieldGoType(sf.Type, m)
		if !ok {
			continue
		}
		m.Fields = append(m.Fields, Field{GoName: sf.Name, Column: colPrefix + ci.Name, GoType: goType})
	}
}

// fieldGoType returns the V of a field's Column[V]: the canonical scalar name
// (scan.GoTypeName) for a scalar field, else the field's Go type expression
// through any pointer, recording each package it names in m. ok is false for a
// type with no expression.
func fieldGoType(t reflect.Type, m *Model) (string, bool) {
	name := scan.GoTypeName(t)
	switch name {
	case "map", "slice", "array", "struct", "interface", "chan", "func", "unsafe.Pointer":
	default:
		return name, true
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return typeExpr(t, m)
}

// typeExpr renders t as Go source, qualifying each named type from a package
// by its package name and recording that package in m.
func typeExpr(t reflect.Type, m *Model) (string, bool) {
	if t.Name() != "" {
		if strings.ContainsAny(t.Name(), "[]") {
			return "", false // an instantiated generic type
		}
		if t.PkgPath() == "" {
			return t.Name(), true // a predeclared type
		}
		pkg := t.String()[:strings.LastIndex(t.String(), ".")]
		if m.imports == nil {
			m.imports = map[string]string{}
		}
		if prev, ok := m.imports[pkg]; ok && prev != t.PkgPath() {
			return "", false // two packages of one name
		}
		m.imports[pkg] = t.PkgPath()
		return pkg + "." + t.Name(), true
	}
	switch t.Kind() {
	case reflect.Pointer:
		e, ok := typeExpr(t.Elem(), m)
		return "*" + e, ok
	case reflect.Slice:
		e, ok := typeExpr(t.Elem(), m)
		return "[]" + e, ok
	case reflect.Array:
		e, ok := typeExpr(t.Elem(), m)
		return fmt.Sprintf("[%d]%s", t.Len(), e), ok
	case reflect.Map:
		k, ok := typeExpr(t.Key(), m)
		if !ok {
			return "", false
		}
		e, ok := typeExpr(t.Elem(), m)
		return "map[" + k + "]" + e, ok
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return "any", true
		}
	}
	return "", false
}

// FromDB introspects the given tables on a live session into Models, mapping each
// column's SQL type to a Go type. Go names are derived with GoName and made
// unique: two columns of a table that map to one name (user_id, user.id) give
// UserID and UserID2, each keeping its own column, and so do two tables.
func FromDB(ctx context.Context, sess liteorm.Session, tables ...string) ([]Model, error) {
	out := make([]Model, 0, len(tables))
	var modelNames Idents
	for _, tbl := range tables {
		cols, err := orm.IntrospectColumns(ctx, sess, tbl)
		if err != nil {
			return nil, err
		}
		if len(cols) == 0 {
			return nil, fmt.Errorf("gen: table %q not found or has no columns", tbl)
		}
		m := Model{GoName: modelNames.Unique(GoName(tbl)), Table: tbl}
		var fieldNames Idents
		for _, c := range cols {
			m.Fields = append(m.Fields, Field{GoName: fieldNames.Unique(GoName(c.Name)), Column: c.Name, GoType: SQLToGo(c.Type, CoarseTypes)})
		}
		out = append(out, m)
	}
	return out, nil
}

// WriteColumns emits a typed <Model>Columns variable (a struct of
// query.Column[V] fields) for each model — for models whose Go struct already
// exists.
func WriteColumns(w io.Writer, pkg string, models ...Model) error {
	return emit(w, pkg, models, false)
}

// WriteModels emits the struct, its TableName method and the <Model>Columns
// variable for each model — for DB-introspected models that have no Go type yet.
func WriteModels(w io.Writer, pkg string, models ...Model) error {
	return emit(w, pkg, models, true)
}

func emit(w io.Writer, pkg string, models []Model, withStruct bool) error {
	imports := map[string]bool{}
	models = slices.Clone(models)
	for i, m := range models {
		for _, f := range m.Fields {
			if f.GoType == "time.Time" {
				imports["time"] = true
			}
		}
		if _, own := m.imports[pkg]; own {
			models[i] = localizeTypes(m, pkg)
		}
		for name, path := range m.imports {
			if name != pkg {
				imports[path] = true
			}
		}
	}
	var b strings.Builder
	b.WriteString("// Code generated by liteorm gen. DO NOT EDIT.\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n")
	for _, path := range slices.Sorted(maps.Keys(imports)) {
		fmt.Fprintf(&b, "\t%q\n", path)
	}
	b.WriteString("\n\t\"liteorm.org/query\"\n)\n\n")
	for _, m := range models {
		if withStruct {
			emitStruct(&b, m)
		}
		emitColumns(&b, m)
	}
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		return fmt.Errorf("gen: formatting generated source: %w\n--- source ---\n%s", err, b.String())
	}
	_, err = w.Write(src)
	return err
}

// localizeTypes returns m with the qualifier pkg dropped from its field types,
// for output into the package of that name.
func localizeTypes(m Model, pkg string) Model {
	qual := regexp.MustCompile(`\b` + regexp.QuoteMeta(pkg) + `\.`)
	fields := slices.Clone(m.Fields)
	for i := range fields {
		fields[i].GoType = qual.ReplaceAllString(fields[i].GoType, "")
	}
	m.Fields = fields
	return m
}

func emitStruct(b *strings.Builder, m Model) {
	fmt.Fprintf(b, "// %s maps table %q.\n", m.GoName, m.Table)
	fmt.Fprintf(b, "type %s struct {\n", m.GoName)
	for _, f := range m.Fields {
		fmt.Fprintf(b, "\t%s %s `db:%q`\n", f.GoName, f.GoType, f.Column)
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(b, "func (%s) TableName() string { return %q }\n\n", m.GoName, m.Table)
}

func emitColumns(b *strings.Builder, m Model) {
	fmt.Fprintf(b, "// %sColumns are typed, compile-time-safe columns for %s.\n", m.GoName, m.GoName)
	fmt.Fprintf(b, "var %sColumns = struct {\n", m.GoName)
	for _, f := range m.Fields {
		fmt.Fprintf(b, "\t%s query.Column[%s]\n", f.GoName, f.GoType)
	}
	b.WriteString("}{\n")
	for _, f := range m.Fields {
		fmt.Fprintf(b, "\t%s: query.Col[%s](%q),\n", f.GoName, f.GoType, f.Column)
	}
	b.WriteString("}\n\n")
}
