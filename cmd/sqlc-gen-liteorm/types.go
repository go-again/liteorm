package main

import (
	"strings"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
	"liteorm.org/gen"
)

// goType maps a sqlc column to a Go type: the catalog type name to a base type
// ([gen.SQLToGo] with precise types), then []T for arrays and *T for nullable
// scalars. A nullable column of an unknown type stays any, which holds nil.
func goType(col *plugin.Column) string {
	if col == nil {
		return "any"
	}
	t := gen.SQLToGo(typeName(col), gen.PreciseTypes)
	if col.GetIsArray() || col.GetArrayDims() > 0 {
		t = "[]" + t
	}
	if !col.GetNotNull() && t != "any" && !strings.HasPrefix(t, "[]") {
		t = "*" + t
	}
	return t
}

func typeName(col *plugin.Column) string {
	return col.GetType().GetName()
}

// lowerCamel makes a lowerCamelCase Go identifier from a column name: the first
// segment is lowercased, later segments are title-cased (with the shared
// initialism table). gen.EmitQuery turns a Go keyword into a valid name.
func lowerCamel(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == ' ' || r == '.' })
	if len(parts) == 0 {
		return "arg"
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(parts[0]))
	for _, p := range parts[1:] {
		b.WriteString(gen.Initialism(p))
	}
	return b.String()
}
