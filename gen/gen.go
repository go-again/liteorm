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
//     orm.IntrospectColumnTypes) and emit the model struct, its TableName method and
//     the <Model>Columns variable for tables that have no Go type yet. The tags hold
//     the types of the columns and the indexes of the table.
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
	"cmp"
	"context"
	"fmt"
	"go/token"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/typedarg"
	"liteorm.org/orm"
)

// Field is a column to generate: its Go name, its db column, and its Go type.
// GoType is the V of the column's query.Column[V]; for a nullable column FromDB
// makes it a pointer (*string), the type of the model struct's field, and the
// Columns variable uses the type it points to.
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
	// keys are the primary-key columns, recorded by FromDB.
	keys map[string]bool
	// sqlTypes holds the SQL type of each column whose field declares it, recorded by FromDB
	// (see describe, and declaredType for a dialect that doesn't tell the whole types).
	sqlTypes map[string]string
	// computed are the columns whose value the database computes, recorded by FromDB.
	computed map[string]bool
	// indexes are those of the table, notNull its NOT NULL columns but for the key, and noAuto
	// says that the program gives an integer key its value, recorded by FromDB (see describe).
	indexes []index
	notNull map[string]bool
	noAuto  bool
	// defaults are the defaults of the columns as the option default: has them, and
	// defaultNotes those that the tags leave out, recorded by FromDB.
	defaults     map[string]string
	defaultNotes []note
	// typeNotes and indexNotes say of what the tags can't declare why, and problem why they
	// declare none of it, recorded by FromDB.
	typeNotes, indexNotes []note
	problem               string
}

// tag returns the struct tag of f's field in the model struct: a db tag with its column, and
// pk for a primary-key column. A field that says more, such as its SQL type or an index, has
// an orm tag, as a db tag takes no such option. Where an orm tag can't hold it either (see
// needsGorm), the field has the db tag, and a gorm tag beside it for the rest.
func (m Model) tag(f Field) string {
	name, gorm := f.Column, m.needsGorm(f)
	if m.keys[f.Column] {
		name += ",pk"
	}
	kind, notNull, readOnly, noAuto := scan.TagORM, "notnull", "readonly", "noauto"
	if gorm {
		kind, notNull, readOnly, noAuto = scan.TagGorm, "not null", "->", "autoIncrement:false"
	}
	var opts []string
	if m.noAuto && m.keys[f.Column] {
		opts = append(opts, noAuto)
	}
	if t := m.sqlTypes[f.Column]; t != "" {
		opts = append(opts, "type:"+t)
	}
	if m.notNull[f.Column] {
		opts = append(opts, notNull)
	}
	if m.computed[f.Column] {
		opts = append(opts, readOnly)
	}
	if def, ok := m.defaults[f.Column]; ok {
		if opts = append(opts, "default:"+def); gorm {
			opts = append(opts, string(scan.OptOmitZero)+":false") // else an insert stores it for a zero value
		}
	}
	opts = append(opts, m.indexOptions(f, kind)...)
	switch {
	case len(opts) == 0:
		return fmt.Sprintf("%s:%q", scan.TagDB, name)
	case gorm:
		for i := range opts {
			opts[i] = strings.ReplaceAll(opts[i], ";", `\;`)
		}
		return fmt.Sprintf("%s:%q %s:%q", scan.TagDB, name, kind, strings.Join(opts, ";"))
	}
	if scan.IsFlagOption(f.Column) || strings.Contains(f.Column, ":") {
		name = "column:" + name // the first token would read as an option
	}
	return fmt.Sprintf("%s:%q", kind, name+","+strings.Join(opts, ","))
}

// declaredType returns the type a field on a column of the reported SQL type
// declares on d, or "" for none: a DATETIME, SMALLDATETIME, DATE, TIME,
// DATETIMEOFFSET, VARCHAR or CHAR column where d binds a value by its column's
// declared type. The value of an untagged field is sent there in a wider type
// (DATETIMEOFFSET, NVARCHAR), which a DATETIME or DATE column doesn't compare equal
// to, a TIME column can't be compared with and an index on a VARCHAR column may not
// serve; or, for a DATETIMEOFFSET column in a database with a location, without its
// offset. So does a BIGINT UNSIGNED column of MySQL, since a number above math.MaxInt64 is
// refused for any column that isn't declared as one, and a BIT column of more bits than one,
// whose bytes the server compares with it as text, and a FLOAT column, whose 0.1 it finds
// different from the float64. A DATE column of SQLite is written as a date only then, and a
// JSON one of MySQL compared with JSON.
func declaredType(d dialect.Dialect, sqlType string) string {
	switch declaredKind(d, sqlType) {
	case typedarg.Unsigned:
		return "bigint unsigned"
	case typedarg.Bits:
		if columnGoType(d, sqlType) == "[]byte" {
			return strings.ToLower(sqlType)
		}
	case typedarg.Single:
		return "float" // an orm tag can't hold the comma of a FLOAT(7,2)
	case typedarg.Date:
		return "date"
	case typedarg.JSON:
		return "json"
	}
	if argKind(d, sqlType) == typedarg.None {
		return ""
	}
	name, _, sized := strings.Cut(strings.ToLower(sqlType), "(")
	switch name {
	case "datetime", "smalldatetime", "date", "time", "datetimeoffset":
		return sqlType
	case "varchar", "char":
		if sized { // a bare VARCHAR would declare one character
			return sqlType
		}
	}
	return ""
}

// argKind returns the kind d binds the values of a sqlType column as.
func argKind(d dialect.Dialect, sqlType string) typedarg.Kind {
	if t, ok := d.(typedarg.Typer); ok {
		return t.ArgKind(sqlType)
	}
	return typedarg.None
}

// declaredKind returns the kind of a sqlType column on a d that has kinds for declared types.
func declaredKind(d dialect.Dialect, sqlType string) typedarg.Kind {
	if u, ok := d.(typedarg.DeclaredTyper); ok {
		return u.DeclaredKind(sqlType)
	}
	return typedarg.None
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
//
// A column's Go name is its field's name. Field names that occur more than once
// among the columns (the City of two embedded Address fields, Home and Work)
// are prefixed with the names of the named embedded fields they are reached
// through (HomeCity, WorkCity); an anonymous embed adds no prefix, as Go
// promotes its fields. A name that still repeats takes a numeric suffix
// (City2), so the names are unique.
func FromType[T any]() Model {
	t := reflect.TypeFor[T]()
	m := Model{GoName: t.Name(), Table: scan.TableNameOf(t)}
	var ws []walkedField
	walkFields(t, nil, scan.ShadowedIn(t), "", nil, &m, &ws)
	m.Fields = uniqueFieldNames(ws)
	return m
}

// walkedField is a column FromType found, with the names of the named
// embedded fields it is reached through.
type walkedField struct {
	path  []string
	field Field
}

// uniqueFieldNames returns the fields of ws named as FromType documents.
func uniqueFieldNames(ws []walkedField) []Field {
	count := map[string]int{}
	for _, w := range ws {
		count[w.field.GoName]++
	}
	var names Idents
	out := make([]Field, len(ws))
	for i, w := range ws {
		name := w.field.GoName
		if count[name] > 1 {
			name = strings.Join(w.path, "") + name
		}
		out[i] = w.field
		out[i].GoName = names.Unique(name)
	}
	return out
}

// walkFields adds the columns of t, which is at the index path index of the model whose
// hidden fields are given.
func walkFields(t reflect.Type, index []int, hidden scan.Shadowed, colPrefix string, path []string, m *Model, out *[]walkedField) {
	for i := range t.NumField() {
		sf := t.Field(i)
		at := append(slices.Clone(index), i)
		if !scan.Flattened(sf) {
			continue
		}
		if ep, emb := scan.EmbeddedInfo(sf); emb {
			et := sf.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			sub := path
			if !sf.Anonymous {
				sub = append(slices.Clone(path), sf.Name)
			}
			walkFields(et, at, hidden, colPrefix+ep, sub, m, out)
			continue
		}
		if scan.IsRelationField(sf) || hidden.Has(at) {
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
		*out = append(*out, walkedField{path, Field{GoName: sf.Name, Column: colPrefix + ci.Name, GoType: goType}})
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
// UserID and UserID2, each keeping its own column, and so do two tables. A
// column whose name would be TableName, the method WriteModels emits, is
// TableName2 by the same rule.
//
// Where the dialect reports nullability and primary keys
// ([dialect.ColumnIntrospector], which every bundled backend implements), a
// nullable column's field is a pointer (*string, *time.Time; a []byte holds
// NULL as nil and stays as it is), and each primary-key column is tagged pk.
// A key column is never a pointer, and each other NOT NULL column is tagged notnull. As for
// any orm model, an integer key that is the table's only one is read as auto-increment; it is
// tagged noauto when the database gives it no number by itself, as an identity, a sequence,
// AUTO_INCREMENT or a default that isn't constant does. Take the noauto out of a copy of the
// model when a trigger gives the number.
//
// A column that the database computes from others (GENERATED ALWAYS AS, a computed column
// of SQL Server), or a ROWVERSION, is tagged readonly, since a write that names it fails.
//
// The tags also hold the column types and the indexes of the table, so that orm.Diff of the
// model and the table is empty on that database, and orm.AutoMigrate makes columns of these
// types and these indexes in a new one of the same kind. A field declares its type where
// LiteORM would make another column for its Go type, and only there (orm:"qty,type:int").
// The type is one of the database the table is on and ties the model to it: take the types
// out of a copy of the model that is for another database as well. It also decides how
// values are bound, so that they compare equal to what the column holds: on SQL Server for
// the time types and the single-byte text types, on MySQL and MariaDB for BIGINT UNSIGNED,
// BIT(n), FLOAT and, on MySQL, JSON, on SQLite for DATE. What an orm tag has no room for, a
// predicate or a type with a comma, is in a gorm tag beside the db tag.
//
// An index or a type that no tag can describe has none, and WriteModels names it in the
// comment of the struct, with the reason: an index over an expression, of another kind or
// with a collation, for example. orm.Diff lists these indexes as removed.
//
// A default that is a plain number, a boolean or a text is in the tag as well
// (orm:"stock,default:1"). It is for the DDL alone: an insert stores a zero value as it is.
// The comment names every other default, such as an expression, a time or a text with a comma,
// as the database writes it. Checks, foreign keys and collations are left out altogether.
func FromDB(ctx context.Context, sess liteorm.Session, tables ...string) ([]Model, error) {
	out := make([]Model, 0, len(tables))
	var modelNames Idents
	_, rich := sess.Dialect().(dialect.ColumnIntrospector)
	for _, tbl := range tables {
		cols, err := orm.IntrospectColumnTypes(ctx, sess, tbl)
		if err != nil {
			return nil, err
		}
		if len(cols) == 0 {
			return nil, fmt.Errorf("gen: table %q not found or has no columns", tbl)
		}
		info := map[string]orm.ColumnInfo{}
		if rich {
			full, err := orm.IntrospectColumns(ctx, sess, tbl)
			if err != nil {
				return nil, err
			}
			for _, c := range full {
				info[c.Name] = c
			}
		}
		computed, err := computedColumns(ctx, sess, tbl)
		if err != nil {
			return nil, err
		}
		m := Model{GoName: modelNames.Unique(GoName(tbl)), Table: tbl, computed: computed}
		var fieldNames Idents
		fieldNames.reserve(modelTableNameMethod)
		for _, c := range cols {
			ci, known := info[c.Name]
			goType := columnGoType(sess.Dialect(), cmp.Or(ci.Type, c.Type))
			switch {
			case ci.PKPos > 0:
				if m.keys == nil {
					m.keys = map[string]bool{}
				}
				m.keys[c.Name] = true
			case known && !ci.NotNull && goType != "[]byte":
				goType = "*" + goType
			}
			if t := declaredType(sess.Dialect(), ci.Type); t != "" {
				if m.sqlTypes == nil {
					m.sqlTypes = map[string]string{}
				}
				m.sqlTypes[c.Name] = t
			}
			m.Fields = append(m.Fields, Field{GoName: fieldNames.Unique(GoName(c.Name)), Column: c.Name, GoType: goType})
		}
		if err := m.describe(ctx, sess, info); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// columnGoType returns the Go type of a field that holds every value of a column of the type
// that d's catalog calls sqlType. It is GoType's, but where the same name stands for
// something else on d, or its values don't fit.
func columnGoType(d dialect.Dialect, sqlType string) string {
	name, mod, _ := strings.Cut(strings.ToLower(sqlType), "(")
	switch name = strings.TrimSpace(name); {
	case declaredKind(d, sqlType) == typedarg.Unsigned, name == "bigint" && strings.HasSuffix(mod, "unsigned"), name == "bigint unsigned":
		return "uint64"
	case name == "year" && d.Features().Has(dialect.FeatOnDuplicateKey):
		return "int64" // the year 0000 reads as 0, and MySQL takes a text of 0 for 2000
	case argKind(d, sqlType) == typedarg.Binary:
		return "[]byte" // SQL Server's TIMESTAMP is no time, and its IMAGE and HIERARCHYID no text
	case name == "bit" && mod != "" && mod != "1)": // MySQL returns the bits as bytes
		return "[]byte"
	case name == "bit" && mod == "" && strings.EqualFold(d.ColumnType(&dialect.Field{GoType: "bool"}), "BOOLEAN"):
		return "string" // Postgres has another type for a bool: this is a string of 0 and 1
	case name == "time" && declaredType(d, sqlType) == "":
		return "string" // MySQL's can be negative or beyond a day, and SQLite's is text
	}
	return GoType(sqlType, CoarseTypes)
}

// computedColumns returns the columns of table whose value the database computes, on a
// dialect that can tell.
func computedColumns(ctx context.Context, sess liteorm.Session, table string) (map[string]bool, error) {
	d, ok := sess.Dialect().(interface{ ComputedColumnsQuery(table string) string })
	if !ok {
		return nil, nil
	}
	rows, err := sess.Query(ctx, d.ComputedColumnsQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	computed := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		computed[name] = true
	}
	return computed, rows.Err()
}

// modelTableNameMethod is the method WriteModels declares on each model struct.
const modelTableNameMethod = "TableName"

// WriteColumns emits a typed <Model>Columns variable (a struct of
// query.Column[V] fields) for each model — for models whose Go struct already
// exists. A field whose GoName is not an exported Go identifier, or repeats
// another of its model, is an error, and nothing is written; so is a
// declaration the file would hold twice (two models of one GoName).
func WriteColumns(w io.Writer, pkg string, models ...Model) error {
	return emit(w, pkg, models, false)
}

// WriteModels emits the struct, its TableName method and the <Model>Columns
// variable for each model — for DB-introspected models that have no Go type yet.
// It checks the fields as WriteColumns does, and a field named TableName,
// which would clash with the method, is an error too (FromDB names such a
// column TableName2). Each field carries a db tag with its column, and pk for
// a primary-key column FromDB found; one with a type, an index or another option
// that FromDB recorded carries an orm tag, or a gorm tag beside the db tag (see FromDB).
// The comment of the struct names what the tags leave out.
//
// A column whose name a db tag can't carry (one with a comma, a backtick or
// surrounding spaces, or named "-") is an error.
func WriteModels(w io.Writer, pkg string, models ...Model) error {
	return emit(w, pkg, models, true)
}

// checkFields reports a field of m the emitted declarations can't hold: one
// whose name is not an exported identifier, is repeated or, with withStruct, is
// the name of the struct's TableName method or whose column a db tag can't name.
func checkFields(m Model, withStruct bool) error {
	seen := map[string]bool{}
	for _, f := range m.Fields {
		switch {
		case !token.IsIdentifier(f.GoName) || !token.IsExported(f.GoName):
			return fmt.Errorf("gen: model %s: field name %q (column %q) is not an exported Go identifier", m.GoName, f.GoName, f.Column)
		case seen[f.GoName]:
			return fmt.Errorf("gen: model %s: two fields are named %s", m.GoName, f.GoName)
		case withStruct && f.GoName == modelTableNameMethod:
			return fmt.Errorf("gen: model %s: field %s (column %q) clashes with the TableName method WriteModels declares", m.GoName, f.GoName, f.Column)
		case withStruct && !taggable(f.Column):
			return fmt.Errorf("gen: model %s: a struct tag can't name column %q (field %s); map that table with a hand-written model or rename the column", m.GoName, f.Column, f.GoName)
		}
		seen[f.GoName] = true
	}
	return nil
}

// taggable reports whether a db tag in a raw string literal can name column and
// be read back as that name: a comma would start the tag's options, "-" would
// leave the field out, spaces around the name are trimmed, and a backtick ends
// the literal.
func taggable(column string) bool {
	name, _ := scan.ParseList(column)
	return name == column && name != "" && name != scan.ColumnSkip && !strings.Contains(name, "`")
}

// bannerName is the generator this package names in the banner of its files.
const bannerName = "liteorm gen"

func emit(w io.Writer, pkg string, models []Model, withStruct bool) error {
	var im Imports
	im.Add(queryPath)
	var b strings.Builder
	for _, m := range models {
		if err := checkFields(m, withStruct); err != nil {
			return err
		}
		for name, path := range m.imports {
			if name != pkg {
				im.Add(path)
			}
		}
		if _, ok := m.imports["time"]; !ok { // else time is the package recorded
			for _, f := range m.Fields {
				im.AddType(f.GoType)
			}
		}
		if _, own := m.imports[pkg]; own {
			m = localizeTypes(m, pkg)
		}
		if withStruct {
			emitStruct(&b, m)
		}
		emitColumns(&b, m)
	}
	return WriteFile(w, bannerName, pkg, im, b.String())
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
	fmt.Fprintf(b, "// %s maps table %q.", m.GoName, m.Table)
	if notes := m.notes(); len(notes) > 0 {
		b.WriteString(" The tags can't say:\n//   - " + strings.Join(notes, "\n//   - "))
	}
	if defaults := m.otherDefaults(); len(defaults) > 0 {
		if len(m.notes()) > 0 {
			b.WriteString("\n//\n//")
		}
		b.WriteString(" The tags leave out the defaults of these columns:\n//   - " + strings.Join(defaults, "\n//   - "))
	}
	fmt.Fprintf(b, "\ntype %s struct {\n", m.GoName)
	for _, f := range m.Fields {
		tag := m.tag(f)
		literal := "`" + tag + "`"
		if strings.ContainsAny(tag, "`\r") {
			literal = strconv.Quote(tag)
		}
		fmt.Fprintf(b, "\t%s %s %s\n", f.GoName, f.GoType, literal)
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(b, "func (%s) %s() string { return %q }\n\n", m.GoName, modelTableNameMethod, m.Table)
}

func emitColumns(b *strings.Builder, m Model) {
	fmt.Fprintf(b, "// %sColumns are typed, compile-time-safe columns for %s.\n", m.GoName, m.GoName)
	fmt.Fprintf(b, "var %sColumns = struct {\n", m.GoName)
	for _, f := range m.Fields {
		fmt.Fprintf(b, "\t%s query.Column[%s]\n", f.GoName, strings.TrimPrefix(f.GoType, "*"))
	}
	b.WriteString("}{\n")
	for _, f := range m.Fields {
		fmt.Fprintf(b, "\t%s: query.Col[%s](%q),\n", f.GoName, strings.TrimPrefix(f.GoType, "*"), f.Column)
	}
	b.WriteString("}\n\n")
}
