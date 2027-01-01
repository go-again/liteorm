package gen

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/internal/relkey"
	"liteorm.org/internal/scan"
)

// This is a source-to-source porter that rewrites gorm struct tags into
// liteorm's native orm tags. It is not a runtime emulator. It rewrites
// `gorm:"…"` struct tags into liteorm's
// native `orm:"…"` tags so a gorm codebase can drop the gorm.io/gorm dependency
// and keep idiomatic, liteorm-native models. It works purely on Go source (AST),
// so it imports no gorm runtime.
//
// liteorm's orm package also reads gorm tags directly; the port is about
// cleanliness and dropping the dependency. Each ported tag keeps the meaning
// gorm gives it, including its read and write permissions (->:false, <-:false,
// …) and -:migration (orm's nomigrate); a note reports each setting the orm tag
// can only approximate. Two things the porter
// rewrites or flags specially: the gorm.DeletedAt field type (rewritten to
// *time.Time + a softdelete tag, whose JSON is null or the time, as gorm's is) and the
// gorm.Model embed (reported with a base struct to declare in its place).
//
// A ported model has no gorm tags left, apart from a field that keeps its gorm
// tag for a setting the orm tag can't carry: an index where: predicate, a
// value containing a comma (type:decimal(10,2), default:'a,b'), or a
// create-only or update-only write (<-:create, <-:update). Such a field
// keeps GORM's column name, and every other field is named by liteorm's
// default (native) naming. To keep the names GORM gave the database, the porter
// writes them out wherever they differ from that default: an explicit orm
// column name (TLSMode -> orm:"tls_mode", also on fields that had no tag) and a
// TableName method (ALBSnippet -> "alb_snippets").

// Note is one porter observation tied to a source position.
type Note struct {
	Pos     string // "line:col"; "file:line:col" from PortPackage
	Message string
}

type edit struct {
	start, end int
	text       string
}

// PortSource rewrites every gorm struct tag in src into a liteorm orm tag and
// returns the modified source plus a report. Only tag literals (and gorm.DeletedAt
// field types) are edited, and TableName methods are added; all other
// formatting is preserved byte-for-byte.
//
// Names are kept GORM-exact. A field's orm tag always names its column, as
// GORM's default naming strategy derives it (TLSMode -> "tls_mode"), and an
// untagged column field of a model gains orm:"<column>" when GORM's name differs
// from liteorm's default (APIKey -> orm:"api_key"). A model gains a TableName
// method when GORM's plural table name differs from liteorm's default, unless
// it declares one or inherits one through an anonymous embed at any depth (GORM
// uses the promoted method, so the porter keeps it and adds a note). As in Go,
// two TableName methods at the shallowest depth promote neither.
//
// A model's single integer key gains the omitzero option, so that an insert writes a key
// that is set, unless its gorm tag has autoIncrement:false or omitzero:false.
//
// A top-level struct counts as a model when it carries a gorm tag, embeds
// gorm.Model, has a gorm.DeletedAt or ID field, embeds anonymously a struct that
// does (type APIUser struct{ Base; … }), or is the type of a relation field of
// another model. A plain API struct with an ID field therefore counts as one too, so
// review the output. An embed through a type alias (type Alias = Base) is an embed
// of the aliased type. Only an anonymous embed promotes methods, so only a struct
// embedded anonymously may go without a TableName: it gets one only when every
// struct embedding it declares or gets its own, which shadows the promoted
// method. Otherwise the porter reports it when it looks like a model or is a
// relation target. A struct flattened through a named `embedded` field can
// still be a model. Every flattened struct's untagged fields get GORM's column
// names. A struct used only through a serializer or codec is not a model: it
// gets no TableName and its untagged fields keep their names, though its gorm
// tags are rewritten like any other.
//
// PortSource sees only src. A type declared elsewhere is invisible to it: an
// untagged field of such a type is reported, not tagged, and so is an
// anonymous embed of one (a standard-library type aside), since it may make the
// embedding struct a model or give it a TableName. Conversely, a TableName the
// porter adds to a struct is inherited by any struct that embeds that one
// outside the ported source; its note says so. Use PortPackage to port a
// package's files together, so a base struct in its own file is resolved.
func PortSource(src []byte) ([]byte, []Note, error) {
	out, notes, err := PortPackage(map[string][]byte{"": src})
	if err != nil {
		return nil, nil, err
	}
	return out[""], notes, nil
}

// PortPackage ports the files of one Go package together, so a model, a base
// struct it embeds and a TableName method may live in different files. files
// maps each file name to its source; the result maps the same names to the
// rewritten sources. Each note's Pos is "file:line:col". It behaves as
// PortSource otherwise; a type declared outside the given files is reported as
// described there. A type declared in two of the files (build-tagged
// variants) is ported by its later declaration only, and reported: port each
// variant on its own.
func PortPackage(files map[string][]byte) (map[string][]byte, []Note, error) {
	fset := token.NewFileSet()
	names := slices.Sorted(maps.Keys(files))
	parsed := make([]*ast.File, 0, len(names))
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, files[name], parser.ParseComments)
		if err != nil {
			return nil, nil, fmt.Errorf("gen: parsing source to port: %w", err)
		}
		parsed = append(parsed, f)
	}

	p := &porter{fset: fset, decls: collectTypes(parsed), edits: map[string][]edit{}}
	for _, f := range parsed {
		ast.Inspect(f, func(n ast.Node) bool {
			if st, ok := n.(*ast.StructType); ok && st.Fields != nil {
				p.portStruct(st)
			}
			return true
		})
	}
	p.tableNameEdits()
	p.declDupNotes()
	p.importsNote()

	outs := make(map[string][]byte, len(files))
	for _, name := range names {
		outs[name] = applyEdits(files[name], p.edits[name])
	}
	return outs, p.notes, nil
}

// porter collects the edits and notes of one PortPackage call.
type porter struct {
	fset      *token.FileSet
	decls     *typeDecls
	edits     map[string][]edit // by file name
	notes     []Note
	retypedIn []string // files whose gorm.DeletedAt fields became *time.Time
}

// note records an observation at position at.
func (p *porter) note(at token.Pos, msg string) {
	pp := p.fset.Position(at)
	pos := fmt.Sprintf("%d:%d", pp.Line, pp.Column)
	if pp.Filename != "" {
		pos = pp.Filename + ":" + pos
	}
	p.notes = append(p.notes, Note{pos, msg})
}

// replace records an edit of the source between start and end (an insertion
// when they are equal).
func (p *porter) replace(start, end token.Pos, text string) {
	from := p.fset.Position(start)
	p.edits[from.Filename] = append(p.edits[from.Filename], edit{from.Offset, p.fset.Position(end).Offset, text})
}

// fieldPlan is how one struct field ports. The zero value leaves it alone.
type fieldPlan struct {
	softDelete bool   // the type is gorm.DeletedAt and becomes *time.Time
	retag      bool   // the tag is replaced by tag
	tag        string // the new tag literal, "" for none
	notes      []string
}

// baseModel stands in for gorm.Model: the same field names, columns and key type, so
// that code which reads the promoted fields or names the embedded Model compiles as
// before, with the soft-delete column as portField writes it.
const baseModel = "type Model struct { " +
	"ID uint `orm:\"id,omitzero\"`; " +
	"CreatedAt time.Time `orm:\"created_at,autocreatetime\"`; " +
	"UpdatedAt time.Time `orm:\"updated_at,autoupdatetime\"`; " +
	"DeletedAt *time.Time `orm:\"deleted_at,softdelete\"` }"

// portStruct ports the fields of one struct type.
func (p *porter) portStruct(st *ast.StructType) {
	if model, ok := p.decls.models[st]; ok {
		for _, n := range p.decls.embeddedIDNotes(model, st) {
			p.note(st.Pos(), n)
		}
	}
	if names := p.decls.unsizedText(st); len(names) > 0 {
		p.note(st.Pos(), fmt.Sprintf("%s: %s %s no size: 255 characters on MySQL and SQL Server, where gorm sets no limit; add size:max, or the size you want, to a column that may hold more (existing columns stay as they are)",
			cmp.Or(p.decls.models[st], p.decls.mixins[st]), strings.Join(names, ", "), map[bool]string{true: "has", false: "have"}[len(names) == 1]))
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 { // embedded
			if p.decls.isGormType(field.Type, gormModel) {
				p.note(field.Pos(), "replace embedded gorm.Model with a struct of your own, declared once: "+baseModel+
					"; embed it instead, and write Model{ID: 1} for gorm.Model{ID: 1}")
			}
			continue
		}
		p.applyField(field, p.portField(st, field))
	}
}

// portField decides how a named field of st ports.
func (p *porter) portField(st *ast.StructType, field *ast.Field) fieldPlan {
	plan := p.planField(st, field)
	if p.decls.models[st] != "" || p.decls.mixins[st] != "" {
		gormContent, _ := tagLookup(field, scan.TagGorm)
		if note := p.decls.unseenStampNote(field, gormContent); note != "" {
			plan.notes = append(plan.notes, note)
		}
	}
	return plan
}

func (p *porter) planField(st *ast.StructType, field *ast.Field) fieldPlan {
	_, isModel := p.decls.models[st]
	plan := fieldPlan{softDelete: p.decls.isGormType(field.Type, gormDeletedAt)}
	gormContent, hasGorm := tagLookup(field, scan.TagGorm)
	if !hasGorm && !plan.softDelete {
		if _, isMixin := p.decls.mixins[st]; !isModel && !isMixin {
			return plan
		}
		var content string
		content, plan.notes = nameUntagged(field, p.decls)
		if !hasColumnTag(field) && p.decls.isRelation(field) {
			rel := p.decls.portRelation(st, field, "")
			if rel.note != "" {
				plan.notes = append(plan.notes, rel.note)
			}
			if rel.gormTag != "" {
				plan.retag, plan.tag = true, addGormTag(field.Tag, rel.gormTag)
				return plan
			}
			if len(rel.options) > 0 {
				content = joinOptions(rel.options...)
			}
		}
		if isModel && p.decls.idLosesKey(st, field) {
			content = joinOptions(cmp.Or(content, "id"), string(scan.OptPK)+":false")
		}
		if p.decls.generatedKey(st, field) {
			content = joinOptions(cmp.Or(content, "id"), string(scan.OptOmitZero))
		}
		if opt := p.decls.autoTimeByName(field, ""); opt != "" {
			content = joinOptions(cmp.Or(content, scan.GormNaming.Column(field.Names[0].Name)), opt)
		}
		if content != "" {
			plan.retag, plan.tag = true, rewriteTag(field.Tag, content)
		}
		return plan
	}

	// Some gorm settings have no orm-tag form, and dropping them would change
	// the schema; such a field keeps its gorm tag, which the orm package reads
	// natively (see gormTagKept).
	fieldName := field.Names[0].Name
	stampsInt := p.decls.isIntegerType(field.Type)
	byName := ""
	if isModel || p.decls.mixins[st] != "" {
		byName = p.decls.autoTimeByName(field, gormContent)
	}
	if reason := gormTagKept(gormContent); reason != "" && !plan.softDelete {
		plan.notes = []string{fmt.Sprintf("kept the gorm tag on %s: %s", fieldName, reason)}
		if !stampsInt {
			for _, u := range autoTimeUnits(gormContent) {
				plan.notes = append(plan.notes, fmt.Sprintf("%s: remove the unit of %s from the gorm tag: gorm ignores it on a time field, and orm rejects it there", fieldName, u))
			}
		}
		kept := p.decls.gormIncludeDeleted(st, gormContent)
		if byName != "" {
			kept = strings.TrimSuffix(kept, ";") + ";" + gormByNameOption[scan.OptKey(byName)]
		}
		if kept != gormContent {
			plan.retag, plan.tag = true, withGormContent(field.Tag, kept)
		}
		return plan
	}

	content, notes := portGormContent(fieldName, gormContent, plan.softDelete)
	use := fieldUse(field)
	column := use == useSerialized || use == useRelation && !p.decls.isRelation(field)
	if column {
		content = dropConstraint(content, &notes)
	}
	content = p.decls.includeDeleted(st, content)
	if !stampsInt {
		for _, u := range autoTimeUnits(gormContent) {
			notes = append(notes, fmt.Sprintf("%s: dropped the unit of %s: gorm ignores it on a time field, and orm rejects it there", fieldName, u))
		}
		content = dropAutoTimeUnits(content)
	}
	if !column && content != scan.ColumnSkip {
		// Every token of an embed's or relation's orm tag is an option.
		_, content, _ = strings.Cut(content, ",")
	}
	if isModel && column && p.decls.idLosesKey(st, field) {
		content = joinOptions(cmp.Or(content, "id"), string(scan.OptPK)+":false")
	}
	if column && !strings.Contains(","+content+",", ","+string(scan.OptOmitZero)+",") && p.decls.generatedKey(st, field) {
		content = joinOptions(cmp.Or(content, "id"), string(scan.OptOmitZero))
	}
	if column && byName != "" && content != scan.ColumnSkip {
		content = joinOptions(cmp.Or(content, scan.GormNaming.Column(fieldName)), byName)
	}
	if !column && use == useRelation && content != scan.ColumnSkip {
		_, hasOrm := tagLookup(field, scan.TagORM)
		rel := p.decls.portRelation(st, field, gormContent)
		if rel.note != "" {
			notes = append(notes, rel.note)
		}
		if rel.gormTag != "" && !hasOrm {
			plan.notes = notes
			return plan // the gorm tag stays
		}
		if len(rel.options) > 0 {
			content = setOptions(content, rel.options, rel.drop)
		}
	}
	if existing, ok := tagLookup(field, scan.TagORM); ok {
		content = mergeOrmContent(existing, content, column)
	}
	plan.retag, plan.tag, plan.notes = true, rewriteTag(field.Tag, content), notes
	return plan
}

// autoTimeByName returns the orm option that spells out gorm's by-name stamp
// for field, a column of a model or of a struct embedded in one: GORM stamps an
// untagged CreatedAt on create and UpdatedAt on create and update when the
// field is a time or an integer. The option is autocreatetime or
// autoupdatetime when gormContent does not set it, and its opt-out
// (autocreatetime:false) when gormContent turns it off, since orm stamps those
// fields by name under GormNaming. It is "" for any other field, for one whose
// gorm tag turns the flag on (portGormContent ports that), and for one with an
// orm or db tag, which is no longer read as gorm's.
func (d *typeDecls) autoTimeByName(field *ast.Field, gormContent string) string {
	if len(field.Names) != 1 {
		return ""
	}
	var key scan.OptKey
	switch field.Names[0].Name {
	case "CreatedAt":
		key = scan.OptAutoCreateTime
	case "UpdatedAt":
		key = scan.OptAutoUpdateTime
	default:
		return ""
	}
	if !d.isIntegerType(field.Type) && !d.isTimeType(field.Type) {
		return ""
	}
	for _, kind := range []scan.TagKind{scan.TagORM, scan.TagDB} {
		if _, ok := tagLookup(field, kind); ok {
			return ""
		}
	}
	set := ""
	for _, e := range gormEntries(gormContent) {
		if e.key == key {
			set = e.raw
			if !e.on() {
				set = string(key) + ":false"
			}
		}
	}
	switch {
	case set == "":
		return string(key)
	case strings.HasSuffix(set, ":false"):
		return set
	}
	return ""
}

// autoTimeUnitValue is the orm tag value of each unit an autocreatetime or
// autoupdatetime option can name.
var autoTimeUnitValue = map[scan.AutoTimeUnit]string{
	scan.AutoTimeMillis: scan.AutoTimeMilli,
	scan.AutoTimeNanos:  scan.AutoTimeNano,
}

// gormByNameOption is the gorm spelling of each by-name stamp option, which a
// field that keeps its gorm tag gets appended to it.
var gormByNameOption = map[scan.OptKey]string{
	scan.OptAutoCreateTime: "autoCreateTime",
	scan.OptAutoUpdateTime: "autoUpdateTime",
}

// autoTimeUnits returns each autoCreateTime or autoUpdateTime entry of
// gormContent that names a unit (milli or nano), as written.
func autoTimeUnits(gormContent string) []string {
	var out []string
	for _, e := range gormEntries(gormContent) {
		if e.key != scan.OptAutoCreateTime && e.key != scan.OptAutoUpdateTime {
			continue
		}
		if _, _, unit, _ := scan.ParseAutoTime(scan.TagGorm, e.option()); unit {
			out = append(out, e.String())
		}
	}
	return out
}

// dropAutoTimeUnits removes the unit from each autocreatetime or
// autoupdatetime option of the orm tag content, leaving the bare flag.
func dropAutoTimeUnits(content string) string {
	parts := strings.Split(content, ",")
	for i, p := range parts {
		k, _, _ := strings.Cut(p, ":")
		if i > 0 && (scan.OptionKey(k) == scan.OptAutoCreateTime || scan.OptionKey(k) == scan.OptAutoUpdateTime) && !strings.HasSuffix(p, ":false") {
			parts[i] = k
		}
	}
	return strings.Join(parts, ",")
}

// withGormContent returns the struct tag literal with content as its gorm tag's
// content.
func withGormContent(tag *ast.BasicLit, content string) string {
	inner, _ := strconv.Unquote(tag.Value)
	out := make([]string, 0, 4)
	for _, p := range parseStructTagPairs(inner) {
		v := p.value
		if scan.TagKind(p.key) == scan.TagGorm {
			v = content
		}
		out = append(out, fmt.Sprintf("%s:%q", p.key, v))
	}
	return tagLiteral(strings.Join(out, " "))
}

// addGormTag returns the struct tag literal, nil for none, with a gorm tag of the given
// content added.
func addGormTag(tag *ast.BasicLit, content string) string {
	inner := ""
	if tag != nil {
		inner, _ = strconv.Unquote(tag.Value)
	}
	return tagLiteral(strings.TrimSpace(fmt.Sprintf("%s %s:%q", inner, scan.TagGorm, content)))
}

// isTimeType reports whether t is time.Time, sql.NullTime, a type defined over one of them
// in the ported source, a struct around a time.Time that converts itself or a pointer to
// one, through local type aliases. A type with a GormDataType method isn't: its method says
// what it is.
func (d *typeDecls) isTimeType(t ast.Expr) bool {
	for range len(d.aliases) + len(d.others) + 2 { // a type defined by itself doesn't compile, but parses
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.Ident:
			target, ok := d.aliases[x.Name]
			if !ok {
				target, ok = d.others[x.Name]
			}
			if d.dataTypes[x.Name] {
				return false
			}
			if !ok {
				return d.converts[x.Name] && wrapsTime(d.structs[x.Name])
			}
			t = target
		case *ast.SelectorExpr:
			pkg, ok := x.X.(*ast.Ident)
			return ok && (pkg.Name == "time" && x.Sel.Name == "Time" || pkg.Name == "sql" && x.Sel.Name == "NullTime")
		default:
			return false
		}
	}
	return false
}

// wrapsTime reports whether ts, nil for none, is a struct with an embedded time.Time alone.
func wrapsTime(ts *ast.TypeSpec) bool {
	if ts == nil {
		return false
	}
	st, ok := ts.Type.(*ast.StructType)
	return ok && st.Fields.NumFields() == 1 && len(st.Fields.List[0].Names) == 0 && types.ExprString(st.Fields.List[0].Type) == "time.Time"
}

// unseenStampNote returns a note on a CreatedAt or UpdatedAt field that gorm stamps if its
// type holds a time, which the ported source doesn't show: a type of another package, or
// one whose GormDataType or Value method decides it. It is "" when the tag settles it.
func (d *typeDecls) unseenStampNote(field *ast.Field, gormContent string) string {
	if len(field.Names) != 1 || hasColumnTag(field) {
		return ""
	}
	opt := map[string]scan.OptKey{"CreatedAt": scan.OptAutoCreateTime, "UpdatedAt": scan.OptAutoUpdateTime}[field.Names[0].Name]
	if opt == "" || slices.ContainsFunc(gormEntries(gormContent), func(e gormEntry) bool { return e.key == opt }) {
		return ""
	}
	t := d.unalias(field.Type)
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	name := types.ExprString(t)
	switch x := t.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok && (pkg.Name == "time" || pkg.Name == "sql") {
			return ""
		}
		return fmt.Sprintf("%s: gorm stamps it if %s is a time, which this source doesn't show; add %s if so", field.Names[0].Name, name, opt)
	case *ast.Ident:
		switch {
		case d.dataTypes[x.Name]:
			return fmt.Sprintf("%s: gorm stamps it if the GormDataType of %s is \"time\", \"int\" or \"uint\"; add %s if so", field.Names[0].Name, name, opt)
		case d.converts[x.Name] && d.isTimeType(t):
			return fmt.Sprintf("%s: gained %s, because %s is a time; gorm doesn't stamp it if the Value of a zero %[3]s is neither NULL, a time nor an integer, so remove the option if that is the case", field.Names[0].Name, opt, name)
		}
	}
	return ""
}

// isIntegerType reports whether t is an integer type or a pointer to one,
// through local type aliases.
func (d *typeDecls) isIntegerType(t ast.Expr) bool {
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.Ident:
			target, ok := d.aliases[x.Name]
			if !ok {
				return integerTypes[x.Name]
			}
			t = target
		default:
			return false
		}
	}
}

// isIntegerKind reports whether t is an integer type or a pointer to one, through local
// type aliases and definitions (type UserID uint).
func (d *typeDecls) isIntegerKind(t ast.Expr) bool {
	for range len(d.others) + 1 { // definitions that never end are invalid Go, but parseable
		if d.isIntegerType(t) {
			return true
		}
		t = d.unalias(t)
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		id, ok := t.(*ast.Ident)
		if !ok || d.others[id.Name] == nil {
			return false
		}
		t = d.others[id.Name]
	}
	return false
}

// integerTypes are the predeclared integer types.
var integerTypes = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
}

// idLosesKey reports whether field, a column of the model st, is a key only
// by its id name while another column of st is a key through a gorm
// primaryKey. gorm leaves such an id column out of the key, while an orm tag
// declaring the other key would make it part of a composite one, so its port
// says pk:false. A gorm ignore entry that skips the field (gormSkips) makes it
// no column; any other ignore value leaves it one.
func (d *typeDecls) idLosesKey(st *ast.StructType, field *ast.Field) bool {
	if len(field.Names) != 1 {
		return false
	}
	for _, kind := range []scan.TagKind{scan.TagORM, scan.TagDB} {
		if _, ok := tagLookup(field, kind); ok {
			return false
		}
	}
	g, _ := tagLookup(field, scan.TagGorm)
	col := ""
	entries := gormEntries(g)
	if gormSkips(entries) {
		return false
	}
	for _, e := range entries {
		switch e.key {
		case scan.OptPK:
			return false
		case scan.OptColumn:
			col = e.value
		}
	}
	return cmp.Or(col, scan.GormNaming.Column(field.Names[0].Name)) == "id" && d.hasGormKey(st, map[string]bool{})
}

// hasGormKey reports whether st has a key through a gorm primaryKey (see gormKeys).
func (d *typeDecls) hasGormKey(st *ast.StructType, seen map[string]bool) bool {
	return len(d.gormKeys(st, seen)) > 0
}

// generatedKey reports whether field, of the model or mixin st, is the single integer
// key of every struct it is a column of, and its tags don't turn off the auto-increment
// or omitzero option such a key has. gorm writes a value the field holds and leaves only
// a zero one to the database, which an orm tag says with omitzero.
func (d *typeDecls) generatedKey(st *ast.StructType, field *ast.Field) bool {
	if len(field.Names) != 1 || !d.isIntegerKind(field.Type) {
		return false
	}
	g, _ := tagLookup(field, scan.TagGorm)
	if slices.ContainsFunc(gormEntries(g), func(e gormEntry) bool {
		return (e.key == scan.OptAutoIncrement || e.key == scan.OptOmitZero) && !e.on()
	}) {
		return false
	}
	isKey := func(st *ast.StructType) (is, alone bool) {
		keys := d.gormKeys(st, map[string]bool{})
		if len(keys) == 0 {
			keys = d.idFields(st, map[string]bool{})
		}
		return slices.Contains(keys, field), len(keys) == 1
	}
	if is, alone := isKey(st); !is || !alone {
		return false
	}
	for _, name := range d.structNames() {
		if is, alone := isKey(d.structType(name)); is && !alone {
			return false
		}
	}
	return true
}

// idFields returns the columns of st and the structs flattened into it that are its key by
// the name id, without an orm or db tag: those a prefix doesn't rename, or when there are
// none, the others.
func (d *typeDecls) idFields(st *ast.StructType, seen map[string]bool) []*ast.Field {
	var prefixed []*ast.Field
	fields := d.columnsWhere(st, "", seen, func(f *ast.Field, entries []gormEntry, prefix string) bool {
		col := ""
		for _, e := range entries {
			switch e.key {
			case scan.OptPK:
				return false
			case scan.OptColumn:
				col = e.value
			}
		}
		if len(f.Names) != 1 || cmp.Or(col, scan.GormNaming.Column(f.Names[0].Name)) != "id" {
			return false
		}
		if prefix != "" {
			prefixed = append(prefixed, f)
		}
		return prefix == ""
	})
	if len(fields) == 0 {
		return prefixed
	}
	return fields
}

// gormKeys returns the fields of st, and of the structs flattened into it, that are keys
// through a gorm primaryKey that no orm or db tag beside it hides and no gorm ignore
// entry skips.
func (d *typeDecls) gormKeys(st *ast.StructType, seen map[string]bool) []*ast.Field {
	return d.columnsWhere(st, "", seen, func(_ *ast.Field, entries []gormEntry, _ string) bool {
		return slices.ContainsFunc(entries, func(e gormEntry) bool { return e.key == scan.OptPK && e.on() })
	})
}

// columnsWhere returns the fields of st, and of the structs flattened into it, that have
// no orm or db tag, that no gorm ignore entry skips and whose gorm entries satisfy keep,
// which also gets the prefix of the column, prefix for those of st itself. seen ends
// embedding cycles.
func (d *typeDecls) columnsWhere(st *ast.StructType, prefix string, seen map[string]bool, keep func(f *ast.Field, entries []gormEntry, prefix string) bool) []*ast.Field {
	var out []*ast.Field
	for _, f := range st.Fields.List {
		if fieldUse(f) == useEmbedded {
			name := d.typeName(f.Type)
			if d.structs[name] != nil && !seen[name] {
				seen[name] = true
				out = append(out, d.columnsWhere(d.structType(name), prefix+embeddedPrefixOf(f), seen, keep)...)
				delete(seen, name)
			}
			continue
		}
		if _, ok := tagLookup(f, scan.TagORM); ok {
			continue
		}
		if _, ok := tagLookup(f, scan.TagDB); ok {
			continue
		}
		g, _ := tagLookup(f, scan.TagGorm)
		entries := gormEntries(g)
		if len(f.Names) > 0 && !gormSkips(entries) && keep(f, entries, prefix) {
			out = append(out, f)
		}
	}
	return out
}

// embeddedIDNotes reports, for the model st, each id column of a struct it
// embeds anonymously and without a prefix that gorm leaves out of the key beside the model's gorm
// primaryKey. The porter can't tag it pk:false in place, since the struct may
// be embedded elsewhere.
func (d *typeDecls) embeddedIDNotes(model string, st *ast.StructType) []string {
	if !d.hasGormKey(st, map[string]bool{}) {
		return nil
	}
	var notes []string
	for _, f := range st.Fields.List {
		name := d.typeName(f.Type)
		if len(f.Names) > 0 || d.structs[name] == nil || embeddedPrefixOf(f) != "" {
			continue
		}
		for _, ef := range d.structType(name).Fields.List {
			if len(ef.Names) == 1 && d.idLosesKey(st, ef) {
				notes = append(notes, fmt.Sprintf("%s: its id column (%s.%s) is no key in gorm, beside the gorm primaryKey, but the ported orm tag makes it part of a composite key: tag it pk:false in %s, or give %s its own field for it", model, name, ef.Names[0].Name, name, model))
			}
		}
	}
	return notes
}

// unsizedText returns the names of the text columns of st, a model or a struct embedded
// in one, that gorm gives no limit on MySQL and SQL Server while orm gives them 255
// characters: those with neither a size nor a type. A key, an indexed column and one with
// a default are bounded in gorm too, and AutoMigrate creates no nomigrate column.
func (d *typeDecls) unsizedText(st *ast.StructType) []string {
	if d.models[st] == "" && d.mixins[st] == "" {
		return nil
	}
	var names []string
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 || fieldUse(f) != useRelation || !d.isText(f.Type) {
			continue
		}
		tag, _ := tagLookup(f, scan.TagGorm)
		entries := gormEntries(tag)
		sized := slices.ContainsFunc(entries, func(e gormEntry) bool {
			_, skipped := scan.ParseGormIgnore(e.value)
			return boundsText(e.key) || e.key == scan.OptIgnore && skipped
		})
		if orm, ok := tagLookup(f, scan.TagORM); ok {
			name, opts := scan.ParseList(orm)
			sized = sized || name == scan.ColumnSkip || slices.ContainsFunc(scan.ParseOptions(opts), func(o scan.Option) bool { return boundsText(o.Key) })
		}
		for _, n := range f.Names {
			if !sized && scan.GormNaming.Column(n.Name) != "id" && n.IsExported() {
				names = append(names, n.Name)
			}
		}
	}
	return names
}

// boundsText reports whether a text column with the option needs no note on its length: the
// option gives it a type or a length, in the tag or in gorm, takes the limit off it in orm
// too (a codec), or keeps AutoMigrate from creating it.
func boundsText(k scan.OptKey) bool {
	switch k {
	case scan.OptSize, scan.OptType, scan.OptPK, scan.OptIndex, scan.OptUniqueIndex, scan.OptUnique, scan.OptDefault, scan.OptCodec, scan.OptNoMigrate:
		return true
	}
	return false
}

// isText reports whether t is stored as text: a string, a type defined as one in the
// ported files without a Scan or Value method, sql.NullString or a pointer to one of them.
func (d *typeDecls) isText(t ast.Expr) bool {
	for range len(d.others) + 1 { // definitions that never end are invalid Go, but parseable
		t = d.unalias(t)
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		switch x := t.(type) {
		case *ast.SelectorExpr:
			return selectorName(x) == "sql.NullString"
		case *ast.Ident:
			if d.converts[x.Name] {
				return false
			}
			def, ok := d.others[x.Name]
			if !ok {
				return x.Name == "string"
			}
			t = def
		default:
			return false
		}
	}
	return false
}

// isRelation reports whether a named field holding no codec and not embedded
// is an association rather than a column, by the rule orm reads the field's
// original tags with (scan.RelationFromTags): a relation option (foreignKey,
// many2many, …) makes it an association unless its type holds no struct, and
// failing that a column name or an option only a column takes (column:, type:,
// not null, …) makes it a column. Tags that decide neither leave it to the
// type: a struct declared in the ported files, or a pointer or slice of one, is
// an association unless it has a Scan or Value method there.
func (d *typeDecls) isRelation(field *ast.Field) bool {
	var raw string
	if field.Tag != nil {
		raw, _ = strconv.Unquote(field.Tag.Value)
	}
	if relation, decided := scan.RelationFromTags(reflect.StructTag(raw)); decided {
		return relation && !d.holdsNoStruct(field.Type)
	}
	name := d.typeName(field.Type)
	return d.structs[name] != nil && !d.converts[name] && columnKind(field.Type, d) != scalarColumn
}

// holdsNoStruct reports whether a field type is known to hold no struct that
// stands for a row, so that orm reads it as a column whatever its tags: a
// type that converts itself (one the porter knows, such as time.Time and the
// sql.Null types, or one with a Scan or Value method in the ported source), or
// a pointer to one, or a predeclared type, time.Time or json.RawMessage, through
// pointers and slices.
func (d *typeDecls) holdsNoStruct(t ast.Expr) bool {
	whole := d.unalias(t)
	for star, ok := whole.(*ast.StarExpr); ok; star, ok = whole.(*ast.StarExpr) {
		whole = d.unalias(star.X)
	}
	switch x := whole.(type) {
	case *ast.SelectorExpr:
		if knownScalars[selectorName(x)] {
			return true
		}
	case *ast.Ident:
		if d.converts[x.Name] {
			return true
		}
	}
	for {
		switch x := d.unalias(t).(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ArrayType:
			if x.Len != nil {
				return false
			}
			t = x.Elt
		case *ast.Ident:
			return basicTypes[x.Name]
		case *ast.SelectorExpr:
			name := selectorName(x)
			return name == "time.Time" || name == "json.RawMessage"
		default:
			return false
		}
	}
}

// selectorName returns a qualified type name as written, such as "sql.NullString",
// or "" for a selector on anything but a package name.
func selectorName(sel *ast.SelectorExpr) string {
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

// joinOptions joins non-empty orm tag parts with commas.
func joinOptions(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), ",")
}

// mergeOrmContent merges ported orm-tag content into the orm tag a field
// already carries, so the field keeps one orm key. column says whether each
// content starts with the column name. The existing tag wins every conflict:
// its column name (when it gives one), an option it sets (a ported option with
// the same key is dropped; noauto and autoincrement count as one key), and a
// skip on either side (the existing tag's content is kept whole).
func mergeOrmContent(existing, ported string, column bool) string {
	exParts, poParts := strings.Split(existing, ","), strings.Split(ported, ",")
	var exName, poName string
	if column {
		exName, exParts = strings.TrimSpace(exParts[0]), exParts[1:]
		poName, poParts = strings.TrimSpace(poParts[0]), poParts[1:]
	}
	if exName == scan.ColumnSkip || ported == scan.ColumnSkip {
		return existing
	}
	conflictKey := func(part string) scan.OptKey {
		raw, _, _ := strings.Cut(part, ":")
		if k := scan.OptionKey(raw); k != scan.OptNoAuto {
			return k
		}
		return scan.OptAutoIncrement
	}
	set := map[scan.OptKey]bool{}
	for _, part := range exParts {
		set[conflictKey(part)] = true
	}
	set[scan.OptOmitZero] = set[scan.OptOmitZero] || set[scan.OptDefault] // it says how the ported default is used
	opts := slices.DeleteFunc(poParts, func(part string) bool { return set[conflictKey(part)] })
	opts = append(opts, exParts...)
	if !column {
		return joinOptions(opts...)
	}
	if name := cmp.Or(exName, poName); name != "" {
		return joinOptions(append([]string{name}, opts...)...)
	}
	if rest := joinOptions(opts...); rest != "" {
		return "," + rest
	}
	return existing
}

// applyField records the edits and notes of a field's plan.
func (p *porter) applyField(field *ast.Field, plan fieldPlan) {
	if plan.softDelete {
		p.retypeDeletedAt(field)
	}
	for _, m := range plan.notes {
		p.note(field.Pos(), m)
	}
	switch {
	case !plan.retag:
	case field.Tag != nil:
		p.replace(field.Tag.Pos(), field.Tag.End(), plan.tag)
	case plan.tag != "":
		p.replace(field.Type.End(), field.Type.End(), " "+plan.tag)
	}
}

// retypeDeletedAt rewrites a gorm.DeletedAt field's type to *time.Time, which
// marshals to the same JSON, null or the time.
func (p *porter) retypeDeletedAt(field *ast.Field) {
	p.replace(field.Type.Pos(), field.Type.End(), "*time.Time")
	if file := p.fset.Position(field.Pos()).Filename; !slices.Contains(p.retypedIn, file) {
		p.retypedIn = append(p.retypedIn, file)
	}
	const how = `rewritten to *time.Time, nil while the row is live: replace x.Valid by x != nil, x.Time by *x and gorm.DeletedAt{} by nil in code that uses it`
	msg := "field type gorm.DeletedAt " + how + ` (ensure the "time" import is present)`
	if id, ok := field.Type.(*ast.Ident); ok {
		msg = fmt.Sprintf(`field type %s (= gorm.DeletedAt) %s (ensure the "time" import is present; remove the alias %s once nothing else uses it)`, id.Name, how, id.Name)
	}
	p.note(field.Type.Pos(), msg)
	if content, ok := tagLookup(field, "json"); ok && slices.Contains(strings.Split(content, ",")[1:], "omitempty") {
		p.note(field.Tag.Pos(), `json omitempty now leaves the field out while the row is live, where gorm.DeletedAt wrote null: remove omitempty to keep the null`)
	}
}

// tableNameEdits adds the TableName methods the ported models need, and notes
// them, the models that get none and the embeds that can't be resolved.
func (p *porter) tableNameEdits() {
	for _, m := range p.decls.tableNameMethods() {
		p.replace(m.after, m.after, m.text)
		p.note(m.after, m.note)
	}
	for _, n := range slices.Concat(p.decls.tableNameNotes(), p.decls.unseenEmbedNotes()) {
		p.note(n.at, n.msg)
	}
}

// declDupNotes reports each type declared twice (build-tagged variants). It can
// only be ported as one of them: the later declaration wins and the earlier is
// left alone.
func (p *porter) declDupNotes() {
	for _, dup := range p.decls.dups {
		first, second := p.fset.Position(dup.earlier), p.fset.Position(dup.later)
		msg := fmt.Sprintf("type %s is declared twice; the porter classified it by the later declaration and left the earlier one unported", dup.name)
		if first.Filename != second.Filename {
			msg = fmt.Sprintf("type %s is declared in both %s and %s (build-tagged variants?); the porter classified it by the declaration in %s and left the one in %s unported: port each variant on its own",
				dup.name, first.Filename, second.Filename, second.Filename, first.Filename)
		}
		p.note(dup.earlier, msg)
	}
}

// importsNote reminds the caller to fix the imports of the files whose
// gorm.DeletedAt fields were retyped.
func (p *porter) importsNote() {
	if len(p.retypedIn) == 0 {
		return
	}
	target := "the result"
	if p.retypedIn[0] != "" {
		target = strings.Join(p.retypedIn, ", ")
	}
	p.notes = append(p.notes, Note{"imports",
		"run `goimports -w` on " + target + ": gorm.io/gorm is likely now unused and time is required"})
}

// applyEdits returns src with edits, which must not overlap, applied and the
// result gofmt'ed so rewritten tags realign. Source that doesn't format is
// returned as edited.
func applyEdits(src []byte, edits []edit) []byte {
	var out []byte
	last := 0
	for _, e := range slices.SortedStableFunc(slices.Values(edits), func(a, b edit) int { return cmp.Compare(a.start, b.start) }) {
		out = append(append(out, src[last:e.start]...), e.text...)
		last = e.end
	}
	out = append(out, src[last:]...)
	if formatted, err := format.Source(out); err == nil {
		return formatted
	}
	return out
}

// tagLookup returns the content of a field's struct tag of kind.
func tagLookup(field *ast.Field, kind scan.TagKind) (string, bool) {
	if field.Tag == nil {
		return "", false
	}
	raw, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return "", false
	}
	return reflect.StructTag(raw).Lookup(string(kind))
}

// gormEntry is one entry of a gorm tag.
type gormEntry struct {
	key      scan.OptKey // canonical option key (scan.OptionKey), or "" for a spelling only the orm tag has (scan.IsORMShorthand)
	raw      string      // the key as written, trimmed and lower-cased
	value    string
	hasValue bool
}

// option returns the entry as a scan option.
func (e gormEntry) option() scan.Option {
	return scan.Option{Key: e.key, Raw: e.raw, Value: e.value, HasValue: e.hasValue}
}

// on reports whether the entry, read as a flag, is set, as GORM reads it: bare,
// or with any value but an empty one and false (see scan.TagKind.Flag).
func (e gormEntry) on() bool { return scan.TagGorm.Flag(e.option()) }

// String returns the entry as key or key:value, with the key as written.
func (e gormEntry) String() string {
	if e.hasValue {
		return e.raw + ":" + e.value
	}
	return e.raw
}

// id is the entry's identity among the entries of one tag: its canonical key,
// or, for a key GORM doesn't read (an orm-only spelling such as pk), its
// spelling marked so that it never equals a canonical key and so never
// overrides an entry GORM honors.
func (e gormEntry) id() string {
	if e.key == "" {
		return "orm-only:" + e.raw
	}
	return string(e.key)
}

// gormSkips reports whether a gorm tag's entries (see gormEntries) skip the
// field entirely: its ignore entry is `-` or `-:all` (see scan.ParseGormIgnore).
func gormSkips(entries []gormEntry) bool {
	return slices.ContainsFunc(entries, func(e gormEntry) bool {
		ig, ok := scan.ParseGormIgnore(e.value)
		return e.key == scan.OptIgnore && ok && ig == scan.GormIgnoreField
	})
}

// gormEntries splits a gorm tag's content into its entries, in order, leaving
// out those with no key and those a later entry overrides. As gorm reads its
// tag, a repeated option takes its last value, whatever its spelling
// (primaryKey, primary_key), and a serializer: value wins over a codec: one
// wherever it appears; every index or uniqueIndex entry declares an index of
// its own, so each is kept.
func gormEntries(gormContent string) []gormEntry {
	var all []gormEntry
	serializer := false
	for _, o := range scan.ParseOptions(scan.SplitGormTag(gormContent)) {
		e := gormEntry{raw: strings.ToLower(o.Raw), value: o.Value, hasValue: o.HasValue}
		// GORM ignores a spelling only the orm tag accepts, so the port drops
		// it with a note like any other key GORM doesn't know.
		if !scan.IsORMShorthand(e.raw) {
			e.key = o.Key
		}
		serializer = serializer || e.raw == scan.GormSerializer && e.value != ""
		all = append(all, e)
	}
	last := map[string]int{}
	for i, e := range all {
		if serializer && e.key == scan.OptCodec && e.raw != scan.GormSerializer {
			continue
		}
		last[e.id()] = i
	}
	var out []gormEntry
	for i, e := range all {
		if last[e.id()] == i || e.key == scan.OptIndex || e.key == scan.OptUniqueIndex {
			out = append(out, e)
		}
	}
	return out
}

// portKind is how a gorm option carries over to the orm tag.
type portKind uint8

const (
	notPorted portKind = iota // no orm-tag form, or one portGormContent builds itself
	portFlag                  // the bare orm key, or nothing when the gorm value turns it off
	portValue                 // the orm key with the gorm value copied as is
)

// portKinds gives the kind of each gorm option by canonical key, which is also
// the key the orm tag uses. The orm tag separates its options with commas, so a
// portValue option whose value contains one can't be ported. Index values are
// absent: their commas separate gorm's own index options, which portGormIndex
// translates one by one.
var portKinds = map[scan.OptKey]portKind{
	scan.OptPK:             portFlag,
	scan.OptAutoIncrement:  portFlag,
	scan.OptUnique:         portFlag,
	scan.OptNotNull:        portFlag,
	scan.OptAutoCreateTime: portFlag,
	scan.OptAutoUpdateTime: portFlag,
	scan.OptSoftDelete:     portFlag, // GORM ignores it; the orm package reads it from either tag
	scan.OptNoMigrate:      portFlag, // likewise; GORM's own form is -:migration

	scan.OptColumn:         portValue, // becomes the tag's first token
	scan.OptDefault:        portValue,
	scan.OptType:           portValue,
	scan.OptSize:           portValue,
	scan.OptCheck:          portValue,
	scan.OptCodec:          portValue,
	scan.OptTZ:             portValue,
	scan.OptEmbeddedPrefix: portValue,
	scan.OptM2M:            portValue,
	scan.OptFK:             portValue,
	scan.OptReferences:     portValue,
	scan.OptJoinFK:         portValue,
	scan.OptJoinRef:        portValue,

	scan.OptPolymorphic:      portValue,
	scan.OptPolymorphicID:    portValue,
	scan.OptPolymorphicType:  portValue,
	scan.OptPolymorphicValue: portValue,
}

// dropConstraint takes the options of a foreign key constraint out of the ported tag of a
// column: GORM ignores constraint: there, and the orm tag rejects it.
func dropConstraint(content string, notes *[]string) string {
	kept := slices.DeleteFunc(strings.Split(content, ","), func(o string) bool {
		k, _, valued := strings.Cut(o, ":")
		drop := valued && scan.IsConstraintOption(scan.OptionKey(k))
		if drop {
			*notes = append(*notes, fmt.Sprintf("dropped %q: gorm ignores a constraint on a column; tag the relation field", o))
		}
		return drop
	})
	return strings.Join(kept, ",")
}

// portConstraint translates the value of a gorm constraint: option: into the actions it names,
// or into constraint:fk when it names none.
func portConstraint(value string) (opts []string, note string) {
	if value == "-" {
		return []string{string(scan.OptConstraint) + ":-"}, ""
	}
	actions, err := scan.ConstraintActions(value)
	if err != nil {
		return nil, fmt.Sprintf("dropped the gorm %v", err)
	}
	for _, k := range []scan.OptKey{scan.OptOnDelete, scan.OptOnUpdate} {
		if a, ok := actions[k]; ok {
			opts = append(opts, scan.ConstraintActionNames[k]+":"+strings.ToLower(a))
		}
	}
	if name, _, _ := strings.Cut(value, ","); name != "" && !strings.Contains(name, ":") {
		note = fmt.Sprintf("dropped the foreign key constraint name %q: the orm tag can't name one", name)
	}
	if len(opts) == 0 {
		opts = []string{string(scan.OptConstraint) + ":fk"}
	}
	return opts, note
}

// portGormContent translates one gorm tag's content into orm tag content,
// supplying GORM's column name for fieldName when the tag gives none. A tag that
// reduces to nothing is dropped when liteorm's default name equals GORM's.
func portGormContent(fieldName, gormContent string, softDelete bool) (string, []string) {
	var column string
	var opts []string
	var notes []string
	var hasPerm, hasDefault bool
	off := map[scan.OptKey]bool{} // the flags the tag turns off
	add := func(o string) { opts = append(opts, o) }
	addKey := func(k scan.OptKey) { // a flag can come from two sources: the type and the tag, or -:migration and nomigrate
		if !slices.Contains(opts, string(k)) {
			add(string(k))
		}
	}
	indexed := scan.GormIndexed(scan.ParseOptions(scan.SplitGormTag(gormContent)))

	for _, e := range gormEntries(gormContent) {
		if e.key == scan.OptCheck {
			name, expr := scan.GormCheck(e.value)
			if name != "" {
				notes = append(notes, fmt.Sprintf("dropped the check constraint name %q: the orm tag declares an unnamed CHECK", name))
			}
			e.value = expr
		}
		kind := portKinds[e.key]
		if kind == portValue && strings.Contains(e.value, ",") {
			notes = append(notes, fmt.Sprintf("dropped gorm tag key %q: its value contains a comma, which the comma-separated orm tag can't carry (declare it in a migration)", e))
			continue
		}
		switch e.key {
		case scan.OptIgnore:
			switch ig, ok := scan.ParseGormIgnore(e.value); {
			case !ok:
				notes = append(notes, fmt.Sprintf("dropped unsupported gorm tag key %q", e))
			case ig == scan.GormIgnoreMigration:
				addKey(scan.OptNoMigrate)
			default:
				return scan.ColumnSkip, notes
			}
		case scan.OptColumn:
			column = e.value
		case scan.OptUniqueIndex, scan.OptIndex:
			if !indexed {
				notes = append(notes, fmt.Sprintf("dropped gorm tag key %q: GORM declares no index when the last index and uniqueIndex entries are empty", e))
				continue
			}
			o, dropped := portGormIndex(e.key == scan.OptUniqueIndex, e.value)
			add(o)
			for _, d := range dropped {
				notes = append(notes, fmt.Sprintf("dropped unsupported gorm index option %q (declare that index in a migration)", d))
			}
		case scan.OptReadPerm, scan.OptWritePerm:
			hasPerm = true
		case scan.OptOmitZero: // the orm package's own key, on for a default
			off[e.key] = !e.on()
		case scan.OptDefault:
			v := strings.TrimSpace(e.value)
			hasDefault = v != ""
			if strings.Contains(v, "(") && strings.Contains(v, ")") && v[0] != '(' && v[0] != '\'' {
				v = "(" + v + ")" // GORM takes it for an expression, the orm tag for text on a string field
			}
			add(string(e.key) + ":" + v)
		case scan.OptM2M:
			add(string(e.key) + ":" + scan.GormJoinTable(e.value))
		case scan.OptJoinFK, scan.OptJoinRef:
			add(string(e.key) + ":" + relkey.GormJoinColumn(e.value))
		case scan.OptConstraint:
			o, note := portConstraint(e.value)
			opts = append(opts, o...)
			if note != "" {
				notes = append(notes, note)
			}
		case scan.OptEmbedded: // GORM embeds the field whatever the value
			addKey(e.key)
		case scan.OptAutoCreateTime, scan.OptAutoUpdateTime:
			switch on, unit, named, _ := scan.ParseAutoTime(scan.TagGorm, e.option()); {
			case !on:
				off[e.key] = true
			case named:
				add(string(e.key) + ":" + autoTimeUnitValue[unit])
			default:
				addKey(e.key)
			}
		default:
			switch kind {
			case portFlag:
				if e.on() {
					addKey(e.key)
				} else {
					off[e.key] = true
				}
			case portValue:
				add(string(e.key) + ":" + e.value)
			default:
				if softDelete && e.key == "zerovalue" && e.value != "" {
					notes = append(notes, fmt.Sprintf("%s: gorm marks a live row with the time %s, orm with NULL, so the ported model finds none of the live rows: set the column to NULL where it holds that time, and drop its default and NOT NULL, before the program runs on the database", fieldName, e.value))
					continue
				}
				notes = append(notes, fmt.Sprintf("dropped unsupported gorm tag key %q", e))
			}
		}
	}
	// A flag turned off is the orm tag's default, apart from the two an orm model
	// infers: an id column is a primary key, and an integer key is auto-increment.
	isID := cmp.Or(column, scan.GormNaming.Column(fieldName)) == "id"
	switch {
	case off[scan.OptPK] && isID:
		add(string(scan.OptPK) + ":false")
	case off[scan.OptAutoIncrement] && (isID || slices.Contains(opts, string(scan.OptPK))):
		addKey(scan.OptNoAuto)
	}
	if hasDefault && !off[scan.OptOmitZero] { // GORM stores the default for a zero value
		i := slices.IndexFunc(opts, func(o string) bool { return strings.HasPrefix(o, string(scan.OptDefault)+":") })
		opts = slices.Insert(opts, i+1, string(scan.OptOmitZero))
	}
	if hasPerm {
		permOpts, permNote := portPermissions(gormContent)
		opts = append(opts, permOpts...)
		if permNote != "" {
			notes = append(notes, permNote)
		}
	}
	if softDelete && !off[scan.OptSoftDelete] {
		addKey(scan.OptSoftDelete)
	}
	if column == "" {
		column = scan.GormNaming.Column(fieldName)
		if len(opts) == 0 && column == scan.NativeNaming.Column(fieldName) {
			return "", notes // tag reduces to the default-derived column; drop it
		}
	}
	return strings.Join(append([]string{column}, opts...), ","), notes
}

// gormTagKept reports why a field keeps its gorm tag instead of being ported,
// or "" when it is ported. A field keeps it when it carries a setting the orm
// tag can't express and dropping it would change the schema or the writes: an
// index where: predicate (a partial unique index would become a stricter full
// one) or composite: name, a type, default, check or other copied value containing a comma
// (decimal(10,2)), or a create-only or update-only write permission (<-:create,
// <-:update). The orm package reads each from the gorm tag. A field is ported
// regardless when an index option the orm package rejects in either tag
// (expression, collate, …) rules out keeping its gorm tag; the port drops that
// option and any comma-bearing value with a note, and writes a create-only or
// update-only field on both.
func gormTagKept(gormContent string) string {
	var dropped, commas []string
	indexed := scan.GormIndexed(scan.ParseOptions(scan.SplitGormTag(gormContent)))
	for _, e := range gormEntries(gormContent) {
		switch {
		case e.key == scan.OptIndex || e.key == scan.OptUniqueIndex:
			if !indexed {
				continue
			}
			_, d := portGormIndex(false, e.value)
			dropped = append(dropped, d...)
		case e.key == scan.OptCheck:
			// A named check ports its expression, which must be comma-free.
			if _, expr := scan.GormCheck(e.value); strings.Contains(expr, ",") {
				commas = append(commas, e.raw)
			}
		case portKinds[e.key] == portValue && strings.Contains(e.value, ","):
			commas = append(commas, e.raw)
		}
	}
	if slices.ContainsFunc(dropped, func(opt string) bool {
		k, _, _ := strings.Cut(opt, ":")
		o := scan.IndexOptionKey(k)
		return o != scan.IndexOptWhere && o != scan.IndexOptComposite
	}) {
		return ""
	}
	var reasons []string
	for _, r := range []struct {
		opt scan.IndexOptKey
		why string
	}{
		{scan.IndexOptWhere, "its where: index predicate has no orm-tag form"},
		{scan.IndexOptComposite, "its composite: index option, which names the index after the table, has no orm-tag form"},
	} {
		if slices.ContainsFunc(dropped, func(opt string) bool { k, _, _ := strings.Cut(opt, ":"); return scan.IndexOptionKey(k) == r.opt }) {
			reasons = append(reasons, r.why)
		}
	}
	switch len(commas) {
	case 0:
	case 1:
		reasons = append(reasons, "its "+commas[0]+": value contains a comma, which the comma-separated orm tag can't carry")
	default:
		reasons = append(reasons, "its "+strings.Join(commas, ":, ")+": values contain commas, which the comma-separated orm tag can't carry")
	}
	switch a := scan.GormAccess(gormContent); {
	case a.Create && !a.Update:
		reasons = append(reasons, "its create-only write permission has no orm-tag form")
	case a.Update && !a.Create:
		reasons = append(reasons, "its update-only write permission has no orm-tag form")
	}
	return strings.Join(reasons, "; ")
}

// portPermissions returns the orm options giving a field the read and write
// permissions its gorm tag's -> and <- entries give (see scan.GormAccess),
// plus a note when the orm tag can't express them exactly. The orm tag has no
// create-only or update-only form; a field ported with one (gormTagKept keeps
// its gorm tag unless an unportable index option forces the port) is written
// on both.
func portPermissions(gormContent string) (opts []string, note string) {
	a := scan.GormAccess(gormContent)
	if !a.Create && !a.Update {
		opts = append(opts, string(scan.OptReadOnly))
	}
	if !a.Read {
		opts = append(opts, string(scan.OptWriteOnly))
	}
	switch {
	case a.Create && !a.Update:
		note = "gorm's <-:" + scan.ParseGormTag(gormContent)[string(scan.OptWritePerm)] + " is written on create only; the orm tag has no create-only form, so the ported field is written on create and update"
	case a.Update && !a.Create:
		note = "gorm's <-:" + scan.ParseGormTag(gormContent)[string(scan.OptWritePerm)] + " is written on update only; the orm tag has no update-only form, so the ported field is written on create and update"
	case !a.Read && !a.Create:
		note = "gorm neither reads nor writes a field tagged ->:false that no <- makes writable; ported as readonly,writeonly (add <- to the gorm tag before porting to have it written)"
	}
	return opts, note
}

// portGormIndex translates one gorm index entry ("[<name>][,<option>...]") into
// the orm-tag form: unique / index for an unnamed index, else
// index:<name>[:<priority>] or uniqueindex:<name>[:<priority>]; a descending column
// adds :desc to either, LiteORM's own nullsFirst and nullsLast :nullsfirst and :nullslast, a
// prefix length :length=<n> and LiteORM's own includeDeleted :includedeleted, also after an empty name (index::desc). The unique and class:UNIQUE options make it a unique index; options
// the orm tag cannot carry (where, expression, …) are returned as dropped.
func portGormIndex(unique bool, v string) (opt string, dropped []string) {
	parts := strings.Split(v, ",")
	name, priority, desc, length, deleted := strings.TrimSpace(parts[0]), "", false, 0, false
	var nulls scan.IndexOptKey
	for _, p := range parts[1:] {
		k, pv, hasValue := strings.Cut(strings.TrimSpace(p), ":")
		pv = strings.TrimSpace(pv)
		switch scan.IndexOptionKey(k) {
		case "":
		case scan.IndexOptPriority:
			priority = pv
		case scan.IndexOptUnique:
			// GORM makes the index unique for a bare unique or any value but an
			// empty one, unique:false included.
			unique = unique || !hasValue || pv != ""
		case scan.IndexOptClass:
			if strings.EqualFold(pv, scan.IndexClassUnique) {
				unique = true
			} else {
				dropped = append(dropped, strings.TrimSpace(p))
			}
		case scan.IndexOptSort:
			var ok bool
			if desc, ok = scan.ParseIndexSort(pv); !ok {
				dropped = append(dropped, strings.TrimSpace(p))
			}
		case scan.IndexOptLength:
			var ok bool
			if length, ok = scan.ParseIndexLength(pv); !ok {
				dropped = append(dropped, strings.TrimSpace(p))
			}
		case scan.IndexOptComposite:
			if name == "" { // a named index has no use for it
				dropped = append(dropped, strings.TrimSpace(p))
			}
		case scan.IndexOptIncludeDeleted:
			deleted = true
		case scan.IndexOptNullsFirst, scan.IndexOptNullsLast:
			nulls = scan.IndexOptionKey(k)
		default:
			dropped = append(dropped, strings.TrimSpace(p))
		}
	}
	deleted = deleted && unique // the orm package refuses it on a plain index
	switch {
	case name != "" || desc || nulls != "" || length > 0 || deleted:
	case unique:
		return string(scan.OptUnique), dropped
	default:
		return string(scan.OptIndex), dropped
	}
	opt = string(scan.OptIndex) + ":" + name
	if unique {
		opt = string(scan.OptUniqueIndex) + ":" + name
	}
	if name != "" && priority != "" {
		opt += ":" + priority
	}
	if desc {
		opt += ":" + scan.IndexSortDesc
	}
	if nulls != "" {
		opt += ":" + string(nulls)
	}
	if length > 0 {
		opt += ":" + string(scan.IndexOptLength) + "=" + strconv.Itoa(length)
	}
	if deleted {
		opt += ":" + string(scan.IndexOptIncludeDeleted)
	}
	return opt, dropped
}

// tagLiteral returns the Go literal of a struct tag: a raw string, or an
// interpreted one when the tag holds something a raw string can't, such as a
// backtick.
func tagLiteral(tag string) string {
	if strconv.CanBackquote(tag) {
		return "`" + tag + "`"
	}
	return strconv.Quote(tag)
}

// rewriteTag rebuilds the struct-tag literal (see tagLiteral), replacing the
// gorm and orm keys with one orm:"ormContent", at the first of their positions,
// and preserving any other keys (json, …). When ormContent is empty both keys
// are dropped.
func rewriteTag(tag *ast.BasicLit, ormContent string) string {
	var inner string
	if tag != nil {
		inner, _ = strconv.Unquote(tag.Value)
	}
	out := make([]string, 0, 4)
	wroteOrm := false
	for _, p := range parseStructTagPairs(inner) {
		switch scan.TagKind(p.key) {
		case scan.TagGorm, scan.TagORM:
			if ormContent != "" && !wroteOrm {
				out = append(out, fmt.Sprintf("%s:%q", scan.TagORM, ormContent))
			}
			wroteOrm = true
		default:
			out = append(out, fmt.Sprintf("%s:%q", p.key, p.value))
		}
	}
	if !wroteOrm && ormContent != "" {
		out = append(out, fmt.Sprintf("%s:%q", scan.TagORM, ormContent))
	}
	if len(out) == 0 {
		return ""
	}
	return tagLiteral(strings.Join(out, " "))
}

type tagPair struct{ key, value string }

// parseStructTagPairs splits a raw struct tag (no backticks) into ordered
// key:"value" pairs, mirroring reflect's own tag scanner.
func parseStructTagPairs(tag string) []tagPair {
	var out []tagPair
	for tag != "" {
		i := 0
		for i < len(tag) && tag[i] == ' ' {
			i++
		}
		tag = tag[i:]
		if tag == "" {
			break
		}
		i = 0
		for i < len(tag) && tag[i] > ' ' && tag[i] != ':' && tag[i] != '"' {
			i++
		}
		if i == 0 || i+1 >= len(tag) || tag[i] != ':' || tag[i+1] != '"' {
			break
		}
		key := tag[:i]
		tag = tag[i+1:] // drop key and ':'
		i = 1
		for i < len(tag) && tag[i] != '"' {
			if tag[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(tag) {
			break
		}
		value, err := strconv.Unquote(tag[:i+1])
		tag = tag[i+1:]
		if err != nil {
			break
		}
		out = append(out, tagPair{key, value})
	}
	return out
}

// gormType is a gorm package type the porter recognizes.
type gormType string

const (
	gormModel     gormType = "Model"     // gorm.Model, embedded: a note asks for its fields spelled out
	gormDeletedAt gormType = "DeletedAt" // gorm.DeletedAt: retyped to *time.Time
)

// isGormType reports whether t is gorm.<name>, written directly or through a
// local alias (type M = gorm.Model).
func (d *typeDecls) isGormType(t ast.Expr, name gormType) bool {
	for {
		id, ok := t.(*ast.Ident)
		if !ok {
			break
		}
		if t, ok = d.aliases[id.Name]; !ok {
			return false
		}
	}
	sel, ok := t.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "gorm" && gormType(sel.Sel.Name) == name
}

// typeDecls indexes the file's top-level struct declarations for model
// detection and TableName emission.
type typeDecls struct {
	structs   map[string]*ast.TypeSpec // top-level struct types, by name
	others    map[string]ast.Expr      // top-level non-struct types (scalar candidates), by name -> definition
	declEnd   map[string]token.Pos     // end of the declaration holding each struct
	models    map[*ast.StructType]string
	mixins    map[*ast.StructType]string   // structs flattened into another (anonymous or `embedded`)
	embedders map[string][]string          // struct -> the structs that embed it anonymously
	blocked   []string                     // models or model-like structs embedded anonymously
	adds      map[string]bool              // memo for addsTableName
	imports   map[string]map[string]string // struct -> its file's imports, local name -> path
	hasMethod map[string]bool              // types with a TableName method in the ported source
	converts  map[string]bool              // types with a Scan or Value method in the ported source
	dataTypes map[string]bool              // types with a GormDataType method in the ported source
	aliases   map[string]ast.Expr          // type aliases (type A = B), by name -> target type
	declared  map[string]token.Pos         // every top-level type, by name -> its (last) declaration
	dups      []dupType                    // type names declared more than once
	traits    map[string]bool              // memo for hasTraits
	softCols  map[*ast.StructType]string   // structs of a soft-delete model, its own or one it embeds -> the soft-delete column
}

// dupType is a type name declared twice: the earlier and the later declaration.
type dupType struct {
	name           string
	earlier, later token.Pos
}

// collectTypes indexes the types declared in files and classifies the structs
// among them.
func collectTypes(files []*ast.File) *typeDecls {
	d := &typeDecls{
		structs: map[string]*ast.TypeSpec{}, others: map[string]ast.Expr{},
		declEnd: map[string]token.Pos{}, models: map[*ast.StructType]string{},
		mixins: map[*ast.StructType]string{}, embedders: map[string][]string{},
		hasMethod: map[string]bool{}, converts: map[string]bool{}, dataTypes: map[string]bool{}, adds: map[string]bool{},
		imports: map[string]map[string]string{}, aliases: map[string]ast.Expr{},
		declared: map[string]token.Pos{}, traits: map[string]bool{}, softCols: map[*ast.StructType]string{},
	}
	tableNames, converters := d.indexDecls(files)
	d.resolveAliases(tableNames, converters)
	serialized := d.classifyFields()
	d.seedModels(serialized)
	d.closeOverRelations()
	d.markBlocked()
	for _, name := range d.structNames() {
		st := d.structType(name)
		if col := d.softDeleteColumn(st, map[string]bool{name: true}); col != "" {
			d.markSoftDelete(st, col)
		}
	}
	return d
}

// softDeleteColumn returns the soft-delete column of st, its own or that of a struct
// flattened into it, or "": a gorm.DeletedAt field, that of gorm.Model, or a field tagged
// softdelete. The option turned off makes a gorm.DeletedAt an ordinary column. seen ends
// embedding cycles.
func (d *typeDecls) softDeleteColumn(st *ast.StructType, seen map[string]bool) string {
	for _, f := range st.Fields.List {
		if fieldUse(f) == useEmbedded {
			if d.isGormType(f.Type, gormModel) {
				return scan.GormNaming.Column(string(gormDeletedAt))
			}
			if name := d.typeName(f.Type); d.structs[name] != nil && !seen[name] {
				seen[name] = true
				if col := d.softDeleteColumn(d.structType(name), seen); col != "" {
					return col
				}
			}
			continue
		}
		tag, _ := tagLookup(f, scan.TagGorm)
		entries := gormEntries(tag)
		col, soft := "", d.isGormType(f.Type, gormDeletedAt)
		for _, e := range entries {
			switch e.key {
			case scan.OptColumn:
				col = e.value
			case scan.OptSoftDelete:
				soft = e.on()
			}
		}
		if orm, ok := tagLookup(f, scan.TagORM); ok {
			name, opts := scan.ParseList(orm)
			col = cmp.Or(name, col)
			for _, o := range scan.ParseOptions(opts) {
				if o.Key == scan.OptSoftDelete {
					soft = o.On()
				}
			}
		}
		if soft && !gormSkips(entries) {
			return cmp.Or(col, scan.GormNaming.Column(f.Names[0].Name))
		}
	}
	return ""
}

// markSoftDelete records col as the soft-delete column of st and of the structs flattened
// into it.
func (d *typeDecls) markSoftDelete(st *ast.StructType, col string) {
	if d.softCols[st] != "" {
		return
	}
	d.softCols[st] = col
	for _, f := range st.Fields.List {
		if name := d.typeName(f.Type); fieldUse(f) == useEmbedded && d.structs[name] != nil {
			d.markSoftDelete(d.structType(name), col)
		}
	}
}

// liveIndexes returns the names, lower-cased, of the indexes st's gorm tags declare with
// a where: predicate on the soft-delete column. Such an index says itself which deleted
// rows it covers, so its port leaves it at that.
func (d *typeDecls) liveIndexes(st *ast.StructType) map[string]bool {
	out := map[string]bool{}
	for _, f := range st.Fields.List {
		tag, _ := tagLookup(f, scan.TagGorm)
		for _, e := range gormEntries(tag) {
			if e.key != scan.OptIndex && e.key != scan.OptUniqueIndex {
				continue
			}
			v := strings.ToLower(e.value)
			if _, where, ok := strings.Cut(v, string(scan.IndexOptWhere)+":"); ok && strings.Contains(where, strings.ToLower(d.softCols[st])) {
				out[indexEntryName(v)] = true
			}
		}
	}
	return out
}

// indexEntryName returns the index name of a gorm index entry's value, lower-cased.
func indexEntryName(v string) string {
	name, _, _ := strings.Cut(v, ",")
	return strings.ToLower(strings.TrimSpace(name))
}

// includeDeleted adds includedeleted to each unique index option of the orm tag content of
// a field of st, when st belongs to a soft-delete model: gorm's unique index covers the
// soft-deleted rows, and orm's does with that option only.
func (d *typeDecls) includeDeleted(st *ast.StructType, content string) string {
	if d.softCols[st] == "" {
		return content
	}
	live := d.liveIndexes(st)
	parts := strings.Split(content, ",")
	for i, p := range parts {
		if i == 0 { // the column name
			continue
		}
		key, v, _ := strings.Cut(p, ":")
		switch scan.OptionKey(key) {
		case scan.OptUnique:
			parts[i] = string(scan.OptUniqueIndex) + "::" + string(scan.IndexOptIncludeDeleted)
		case scan.OptUniqueIndex:
			name, _, _ := strings.Cut(v, ":")
			if !live[strings.ToLower(name)] && !strings.HasSuffix(p, ":"+string(scan.IndexOptIncludeDeleted)) {
				if !strings.Contains(v, ":") {
					p = string(scan.OptUniqueIndex) + ":" + v
				}
				parts[i] = p + ":" + string(scan.IndexOptIncludeDeleted)
			}
		}
	}
	return strings.Join(parts, ",")
}

// gormIncludeDeleted is includeDeleted for the gorm tag content a field keeps, where the
// option, written includeDeleted, follows the index name.
func (d *typeDecls) gormIncludeDeleted(st *ast.StructType, content string) string {
	if d.softCols[st] == "" {
		return content
	}
	const opt = ",includeDeleted"
	live, indexed := d.liveIndexes(st), scan.GormIndexed(scan.ParseOptions(scan.SplitGormTag(content)))
	parts := strings.Split(content, ";")
	for i, p := range parts {
		o := scan.ParseOptions([]string{p})
		if len(o) == 0 {
			continue
		}
		switch o[0].Key {
		case scan.OptUnique:
			if scan.TagGorm.Flag(o[0]) {
				parts[i] = "uniqueIndex:" + opt
			}
		case scan.OptIndex, scan.OptUniqueIndex:
			ported, _ := portGormIndex(o[0].Key == scan.OptUniqueIndex, o[0].Value)
			if !indexed || !strings.HasPrefix(ported, string(scan.OptUnique)) || live[indexEntryName(o[0].Value)] || strings.HasSuffix(ported, ":"+string(scan.IndexOptIncludeDeleted)) {
				continue
			}
			entry, rest, more := strings.Cut(p, ",")
			if !o[0].HasValue {
				entry = strings.TrimSpace(entry) + ":"
			}
			if parts[i] = entry + opt; more {
				parts[i] += "," + rest
			}
		}
	}
	return strings.Join(parts, ";")
}

// indexDecls records every top-level type declaration, and returns the types
// declaring a TableName method and those declaring a Scan or Value method,
// possibly through an alias.
func (d *typeDecls) indexDecls(files []*ast.File) (tableNames, converters []string) {
	for _, f := range files {
		imports := fileImports(f)
		for _, decl := range f.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					d.indexType(spec.(*ast.TypeSpec), decl.End(), imports)
				}
			case *ast.FuncDecl:
				if decl.Recv == nil || len(decl.Recv.List) != 1 {
					continue
				}
				name := baseIdent(decl.Recv.List[0].Type)
				switch {
				case name == "":
				case decl.Name.Name == "TableName":
					tableNames = append(tableNames, name)
				case decl.Name.Name == "Scan" || decl.Name.Name == "Value":
					converters = append(converters, name)
				case decl.Name.Name == "GormDataType":
					d.dataTypes[name] = true
				}
			}
		}
	}
	return tableNames, converters
}

// indexType records one type spec of a declaration ending at declEnd, in a file
// with the given imports.
func (d *typeDecls) indexType(ts *ast.TypeSpec, declEnd token.Pos, imports map[string]string) {
	name := ts.Name.Name
	if prev, ok := d.declared[name]; ok {
		d.dups = append(d.dups, dupType{name, prev, ts.Pos()})
	}
	d.declared[name] = ts.Pos()
	if ts.Assign.IsValid() {
		d.aliases[name] = ts.Type
		return
	}
	if _, ok := ts.Type.(*ast.StructType); !ok {
		d.others[name] = ts.Type
		return
	}
	d.structs[name] = ts
	d.declEnd[name] = declEnd
	d.imports[name] = imports
}

// resolveAliases drops alias chains that never end (invalid Go, but parseable),
// so following an alias always terminates, then credits each TableName receiver
// (func (A) TableName() with type A = Base) and each Scan or Value receiver to
// the type it stands for.
func (d *typeDecls) resolveAliases(tableNames, converters []string) {
	for name := range d.aliases {
		if d.aliasLoops(name) {
			delete(d.aliases, name)
		}
	}
	for _, r := range tableNames {
		d.hasMethod[d.typeName(&ast.Ident{Name: r})] = true
	}
	for _, r := range converters {
		d.converts[d.typeName(&ast.Ident{Name: r})] = true
	}
}

// classifyFields finds the mixins: a struct flattened into another (an
// anonymous embed or an `embedded` field) has its fields as columns of the
// outer struct. Only an anonymous embed promotes methods, so only a struct
// embedded anonymously can't carry a TableName — it would rename every struct
// embedding it. The structs stored through a serializer or codec are returned:
// each is a value, not a model.
func (d *typeDecls) classifyFields() (serialized map[string]bool) {
	serialized = map[string]bool{}
	for _, outer := range d.structNames() {
		for _, field := range d.structType(outer).Fields.List {
			name := d.typeName(field.Type)
			if d.structs[name] == nil {
				continue
			}
			switch fieldUse(field) {
			case useEmbedded:
				d.mixins[d.structType(name)] = name
				if len(field.Names) == 0 && !slices.Contains(d.embedders[name], outer) {
					d.embedders[name] = append(d.embedders[name], outer)
				}
			case useSerialized:
				serialized[name] = true
			}
		}
	}
	return serialized
}

// seedModels marks the structs that look like GORM models, directly or through
// a struct they embed (see hasTraits), leaving out structs that are themselves
// embedded anonymously or only serialized.
func (d *typeDecls) seedModels(serialized map[string]bool) {
	for _, name := range d.structNames() {
		if len(d.embedders[name]) == 0 && !serialized[name] && d.hasTraits(name) {
			d.models[d.structType(name)] = name
		}
	}
}

// hasTraits reports whether the struct name looks like a GORM model, directly
// or through a struct it embeds anonymously (type APIUser struct{ Base; … }
// with Base holding the ID).
func (d *typeDecls) hasTraits(name string) bool {
	return d.findTraits(name, map[string]bool{})
}

// findTraits is hasTraits, with the structs being visited in seen to end
// embedding cycles through pointers.
func (d *typeDecls) findTraits(name string, seen map[string]bool) bool {
	if v, ok := d.traits[name]; ok {
		return v
	}
	if seen[name] {
		return false
	}
	seen[name] = true
	st := d.structType(name)
	v := d.looksLikeGormModel(st) || slices.ContainsFunc(st.Fields.List, func(field *ast.Field) bool {
		emb := d.typeName(field.Type)
		return len(field.Names) == 0 && d.structs[emb] != nil && d.findTraits(emb, seen)
	})
	d.traits[name] = v
	return v
}

// closeOverRelations adds every struct a model references through a relation
// field, transitively. A relation target is a table even when it is also
// embedded somewhere.
func (d *typeDecls) closeOverRelations() {
	queue := d.modelNames()
	for len(queue) > 0 {
		st := d.structType(queue[0])
		queue = queue[1:]
		for _, field := range st.Fields.List {
			name := d.typeName(field.Type)
			if d.structs[name] == nil || fieldUse(field) != useRelation || !d.isRelation(field) || d.isModel(name) {
				continue
			}
			d.models[d.structType(name)] = name
			queue = append(queue, name)
		}
	}
}

// markBlocked records the structs embedded anonymously that are also tables (a
// relation target) or look like models. Each gets no TableName unless every
// struct embedding it has one; tableNameNotes reports the rest.
func (d *typeDecls) markBlocked() {
	for _, name := range d.structNames() {
		if len(d.embedders[name]) > 0 && (d.isModel(name) || d.hasTraits(name)) {
			d.blocked = append(d.blocked, name)
		}
	}
}

// structType returns the declaration of the indexed struct name.
func (d *typeDecls) structType(name string) *ast.StructType {
	return d.structs[name].Type.(*ast.StructType)
}

// isModel reports whether the indexed struct name is a model.
func (d *typeDecls) isModel(name string) bool {
	_, ok := d.models[d.structType(name)]
	return ok
}

type fieldUseKind int

const (
	useRelation   fieldUseKind = iota // a column or an association
	useEmbedded                       // flattened into the enclosing struct
	useSerialized                     // stored as one encoded column
)

// fieldUse classifies how a struct-typed field holds its type: flattened (an
// anonymous embed, or an `embedded` tag), serialized (a gorm serializer or an
// orm/gorm codec), or otherwise as an association.
func fieldUse(field *ast.Field) fieldUseKind {
	if len(field.Names) == 0 {
		return useEmbedded
	}
	if g, ok := tagLookup(field, scan.TagGorm); ok {
		use := useRelation
		for _, e := range gormEntries(g) {
			switch e.key {
			case scan.OptEmbedded:
				return useEmbedded
			case scan.OptCodec:
				use = useSerialized
			}
		}
		if use != useRelation {
			return use
		}
	}
	if o, ok := tagLookup(field, scan.TagORM); ok {
		for opt := range strings.SplitSeq(o, ",") {
			k, _, _ := strings.Cut(opt, ":")
			switch scan.OptionKey(k) {
			case scan.OptEmbedded:
				return useEmbedded
			case scan.OptCodec:
				return useSerialized
			}
		}
	}
	return useRelation
}

type posNote struct {
	at  token.Pos
	msg string
}

type tableNameMethod struct {
	after      token.Pos
	text, note string
}

// tableNameMethods returns a TableName method for every model addsTableName
// accepts, grouped per declaration, in source order.
func (d *typeDecls) tableNameMethods() []tableNameMethod {
	byEnd := map[token.Pos]*tableNameMethod{}
	var out []*tableNameMethod
	for _, name := range d.modelNames() {
		if !d.addsTableName(name) {
			continue
		}
		gormTable := scan.GormNaming.Table(name)
		end := d.declEnd[name]
		m := byEnd[end]
		if m == nil {
			m = &tableNameMethod{after: end}
			byEnd[end] = m
			out = append(out, m)
		}
		m.text += fmt.Sprintf("\n\n// TableName returns the table GORM created for %s.\nfunc (%s) TableName() string { return %q }", name, name, gormTable)
		if m.note != "" {
			m.note += "; "
		}
		m.note += fmt.Sprintf("added %s.TableName() returning GORM's table name %q", name, gormTable)
		m.note += fmt.Sprintf(" (a struct embedding %s anonymously outside the ported files inherits this method, so give each such struct its own TableName())", name)
	}
	res := make([]tableNameMethod, len(out))
	for i, m := range out {
		res[i] = *m
	}
	return res
}

// needsTableName reports whether name's GORM table differs from liteorm's
// default and the porter could declare a method for it: no TableName of its own
// and no type parameters.
func (d *typeDecls) needsTableName(name string) bool {
	return !d.hasMethod[name] && d.structs[name].TypeParams == nil &&
		scan.GormNaming.Table(name) != scan.NativeNaming.Column(name)
}

// addsTableName reports whether the porter adds a TableName to the model name.
// It doesn't when the model inherits one through an anonymous embed (at any
// depth): GORM uses that promoted method, so the ported code must too. A model
// that is itself embedded anonymously gets one only when every struct
// embedding it declares or gets its own, which shadows the promoted method.
func (d *typeDecls) addsTableName(name string) bool {
	if v, ok := d.adds[name]; ok {
		return v
	}
	d.adds[name] = false // breaks embedding cycles through pointers
	v := d.isModel(name) && d.needsTableName(name) && d.inheritedTableName(name) == ""
	for _, e := range d.embedders[name] {
		if v && !d.hasMethod[e] && !d.addsTableName(e) {
			v = false
		}
	}
	d.adds[name] = v
	return v
}

// inheritedTableName returns the struct embedded anonymously in name whose
// TableName Go promotes into name, or "" when none is promoted. As in Go, the
// shallowest embedding depth with a TableName decides; two or more at that
// depth are ambiguous, so none is promoted.
func (d *typeDecls) inheritedTableName(name string) string {
	level := []string{name}
	for range len(d.structs) { // deeper than the number of structs only repeats a pointer cycle
		var next, found []string
		for _, n := range level {
			for _, field := range d.structType(n).Fields.List {
				emb := d.typeName(field.Type)
				if len(field.Names) != 0 || d.structs[emb] == nil {
					continue
				}
				if d.hasMethod[emb] {
					found = append(found, emb)
				}
				next = append(next, emb)
			}
		}
		switch {
		case len(found) == 1:
			return found[0]
		case len(found) > 1, len(next) == 0:
			return ""
		}
		level = next
	}
	return ""
}

// tableNameNotes reports the models that get no TableName although GORM's
// table name differs from liteorm's default: one that inherits a TableName
// through an anonymous embed, a struct embedded anonymously that is also a
// table (a relation target) or looks like a model, where a method of its own
// would be promoted into a struct embedding it, and a struct that only might be
// a model, since it holds the key of one.
func (d *typeDecls) tableNameNotes() []posNote {
	var notes []posNote
	for _, name := range d.modelNames() {
		if !d.needsTableName(name) {
			continue
		}
		if src := d.inheritedTableName(name); src != "" {
			notes = append(notes, posNote{d.structs[name].Pos(), fmt.Sprintf(
				"%s inherits TableName() from the embedded %s, as it did under GORM, so no TableName() was added for it; its table name comes from %s", name, src, src)})
		}
	}
	for _, name := range d.blocked {
		gormTable := scan.GormNaming.Table(name)
		if !d.needsTableName(name) || d.addsTableName(name) || d.inheritedTableName(name) != "" {
			continue
		}
		in := strings.Join(d.embedders[name], ", ")
		msg := fmt.Sprintf("%s is embedded anonymously in %s, so no TableName() was added for it (%s would inherit the method); if %s is also used as a table on its own, GORM named it %q", name, in, in, name, gormTable)
		if d.isModel(name) {
			msg = fmt.Sprintf("%s is a table (a relation target) and is also embedded anonymously in %s, so no TableName() was added for it (a struct embedding it without a TableName() of its own would inherit the method); GORM named its table %q: use orm.UseNamingStrategy(orm.GormNaming), or add %s.TableName() by hand once every struct embedding it declares its own", name, in, gormTable, name)
		}
		notes = append(notes, posNote{d.structs[name].Pos(), msg})
	}
	for _, name := range d.structNames() {
		if key := d.keyOfModel(name); key != "" && d.needsTableName(name) {
			notes = append(notes, posNote{d.structs[name].Pos(), fmt.Sprintf(
				"%s has no gorm tag and no ID, so it was not taken for a model and got no TableName(); if it is the model of a table, for which its %s speaks, GORM named that %q", name, key, scan.GormNaming.Table(name))})
		}
	}
	return notes
}

// keyOfModel returns the field by which the struct name looks like a row that refers to a
// model, UserID beside a model User, or "" when it has none, is a model or is part of another
// struct.
func (d *typeDecls) keyOfModel(name string) string {
	st := d.structType(name)
	if _, mixin := d.mixins[st]; mixin || d.isModel(name) || d.converts[name] || len(d.embedders[name]) > 0 {
		return ""
	}
	for _, field := range st.Fields.List {
		for _, n := range field.Names {
			if m, ok := strings.CutSuffix(n.Name, "ID"); ok && d.structs[m] != nil && d.isModel(m) {
				return n.Name
			}
		}
	}
	return ""
}

// unseenEmbedNotes reports each anonymous embed of a type declared outside the
// ported files (gorm.Model aside, which is reported on its own). The porter
// can't tell whether it carries model traits, columns or a TableName, any of
// which changes how the embedding struct ports.
func (d *typeDecls) unseenEmbedNotes() []posNote {
	var notes []posNote
	for _, name := range d.structNames() {
		for _, field := range d.structType(name).Fields.List {
			if len(field.Names) != 0 || d.isGormType(field.Type, gormModel) {
				continue
			}
			if id := d.typeName(field.Type); id != "" && (d.structs[id] != nil || d.others[id] != nil || basicTypes[id]) {
				continue
			}
			if d.fromStdlib(name, field.Type) {
				continue // sync.Mutex and the like: never a model
			}
			emb := types.ExprString(field.Type)
			if target := d.unalias(field.Type); target != field.Type {
				emb += " (= " + types.ExprString(target) + ")"
			}
			notes = append(notes, posNote{field.Pos(), d.unseenEmbedMsg(name, emb)})
		}
	}
	return notes
}

// unseenEmbedMsg words the note for the struct name embedding emb, a type
// outside the ported files, by how name itself ports.
func (d *typeDecls) unseenEmbedMsg(name, emb string) string {
	msg := fmt.Sprintf("%s embeds %s, which is not among the ported files: ", name, emb)
	switch {
	case d.addsTableName(name):
		return msg + fmt.Sprintf("if %s declared TableName() under GORM, %s inherited it, so remove the TableName() added for %s; port its file too (PortPackage) to have its fields named", emb, name, name) + d.unseenSoftDeleteMsg(name, emb)
	case d.isModel(name):
		return msg + "port its file too (PortPackage) to have its fields named, and check whether it declared TableName() under GORM" + d.unseenSoftDeleteMsg(name, emb)
	}
	msg += fmt.Sprintf("if %s carries a primary key or gorm tags, %s is a model; port its file too (PortPackage), or check %s's untagged column fields by hand", emb, name, name)
	if d.needsTableName(name) {
		msg += fmt.Sprintf(" and add TableName() returning %q unless %s declared one under GORM", scan.GormNaming.Table(name), emb)
	}
	return msg
}

// unseenSoftDeleteMsg adds to the note for the model name embedding emb, a type outside
// the ported files, what a soft-delete column there means for name's unique indexes.
func (d *typeDecls) unseenSoftDeleteMsg(name, emb string) string {
	st := d.structType(name)
	if d.softCols[st] != "" || !slices.ContainsFunc(st.Fields.List, func(f *ast.Field) bool {
		tag, _ := tagLookup(f, scan.TagGorm)
		return slices.ContainsFunc(gormEntries(tag), func(e gormEntry) bool {
			o, _ := portGormIndex(e.key == scan.OptUniqueIndex, e.value)
			return e.key == scan.OptUnique && e.on() || (e.key == scan.OptIndex || e.key == scan.OptUniqueIndex) && strings.HasPrefix(o, string(scan.OptUnique))
		})
	}) {
		return ""
	}
	return fmt.Sprintf("; if %s has a gorm.DeletedAt field, write the unique indexes of %s as %s:<name>:%s, since they cover soft-deleted rows under GORM", emb, name, scan.OptUniqueIndex, scan.IndexOptIncludeDeleted)
}

// stdlibRoots are the first path elements of the standard library's importable
// packages ("net" for "net/http"). A module path may lack a dot ("myapp/common"),
// so the shape of a path can't tell a standard-library import apart; the list
// can. A test checks it against the toolchain's GOROOT.
var stdlibRoots = map[string]bool{
	"C": true, "archive": true, "arena": true, "bufio": true, "builtin": true,
	"bytes": true, "cmp": true, "compress": true, "container": true,
	"context": true, "crypto": true, "database": true, "debug": true,
	"embed": true, "encoding": true, "errors": true, "expvar": true,
	"flag": true, "fmt": true, "go": true, "hash": true, "html": true,
	"image": true, "index": true, "io": true, "iter": true, "log": true,
	"maps": true, "math": true, "mime": true, "net": true, "os": true,
	"path": true, "plugin": true, "reflect": true, "regexp": true,
	"runtime": true, "simd": true, "slices": true, "sort": true,
	"strconv": true, "strings": true, "structs": true, "sync": true,
	"syscall": true, "testing": true, "text": true, "time": true,
	"unicode": true, "unique": true, "unsafe": true, "uuid": true, "weak": true,
}

// fromStdlib reports whether t, a field type of struct name, is a type from the
// standard library (sync.Mutex, *http.Client), judged by its import path.
func (d *typeDecls) fromStdlib(name string, t ast.Expr) bool {
	t = d.unalias(t)
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	sel, ok := t.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	path, ok := d.imports[name][pkg.Name]
	if !ok {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return stdlibRoots[first]
}

// fileImports maps a file's import names (the explicit name, else the last
// path element) to their paths.
func fileImports(f *ast.File) map[string]string {
	m := map[string]string{}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		m[name] = path
	}
	return m
}

// structNames returns the indexed structs in declaration order.
func (d *typeDecls) structNames() []string {
	return slices.SortedFunc(maps.Keys(d.structs), d.byDeclPos)
}

// modelNames returns the models in declaration order.
func (d *typeDecls) modelNames() []string {
	return slices.SortedFunc(maps.Values(d.models), d.byDeclPos)
}

// byDeclPos compares two indexed structs by the position of their declaration.
func (d *typeDecls) byDeclPos(a, b string) int {
	return cmp.Compare(d.structs[a].Pos(), d.structs[b].Pos())
}

// looksLikeGormModel reports whether a struct carries a gorm tag, embeds
// gorm.Model, or has a gorm.DeletedAt or ID field.
func (d *typeDecls) looksLikeGormModel(st *ast.StructType) bool {
	for _, field := range st.Fields.List {
		if d.isGormType(field.Type, gormModel) || d.isGormType(field.Type, gormDeletedAt) {
			return true
		}
		if _, ok := tagLookup(field, scan.TagGorm); ok {
			return true
		}
		for _, n := range field.Names {
			if n.Name == "ID" {
				return true
			}
		}
	}
	return false
}

// hasColumnTag reports whether field has an orm or db tag, which it then keeps.
func hasColumnTag(field *ast.Field) bool {
	_, orm := tagLookup(field, scan.TagORM)
	_, db := tagLookup(field, scan.TagDB)
	return orm || db
}

// nameUntagged returns the orm tag content for an untagged field of a model, or of
// a mixin flattened into one (empty when none is needed), plus any notes: GORM's
// column name when it differs from liteorm's default. A field that already has an
// orm or db tag keeps it.
func nameUntagged(field *ast.Field, d *typeDecls) (string, []string) {
	if len(field.Names) == 0 {
		return "", nil
	}
	if hasColumnTag(field) {
		return "", nil
	}
	var differs []string
	for _, n := range field.Names {
		if n.IsExported() && scan.GormNaming.Column(n.Name) != scan.NativeNaming.Column(n.Name) {
			differs = append(differs, n.Name)
		}
	}
	if len(differs) == 0 {
		return "", nil
	}
	switch columnKind(field.Type, d) {
	case notColumn:
		return "", nil
	case unknownKind:
		var notes []string
		for _, name := range differs {
			col := scan.GormNaming.Column(name)
			notes = append(notes, fmt.Sprintf("field %s: if it is a column, GORM named it %q; add orm:%q to keep that name", name, col, col))
		}
		return "", notes
	}
	if len(field.Names) > 1 {
		return "", []string{fmt.Sprintf("fields %s share a declaration but need different GORM column names; split them and add orm:\"<column>\" to each", strings.Join(differs, ", "))}
	}
	return scan.GormNaming.Column(field.Names[0].Name), nil
}

type fieldKind int

const (
	scalarColumn fieldKind = iota
	notColumn
	unknownKind
)

// knownScalars are imported types the porter knows map to a single column.
var knownScalars = map[string]bool{
	"time.Time": true, "gorm.DeletedAt": true, "json.RawMessage": true,
	"sql.NullString": true, "sql.NullInt64": true, "sql.NullInt32": true,
	"sql.NullInt16": true, "sql.NullByte": true, "sql.NullFloat64": true,
	"sql.NullBool": true, "sql.NullTime": true,
}

// columnKind classifies a field type syntactically: a scalar column, not a
// column (a relation, map, func, …), or unknown (declared elsewhere).
func columnKind(t ast.Expr, d *typeDecls) fieldKind {
	switch t := t.(type) {
	case *ast.StarExpr:
		return columnKind(t.X, d)
	case *ast.Ident:
		if target, ok := d.aliases[t.Name]; ok {
			return columnKind(target, d)
		}
		switch {
		case basicTypes[t.Name], d.others[t.Name] != nil:
			return scalarColumn
		case d.structs[t.Name] != nil:
			return notColumn
		}
		return unknownKind
	case *ast.ArrayType:
		if el, ok := t.Elt.(*ast.Ident); ok && t.Len == nil && (el.Name == "byte" || el.Name == "uint8") {
			return scalarColumn
		}
		return notColumn
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok && knownScalars[pkg.Name+"."+t.Sel.Name] {
			return scalarColumn
		}
		return unknownKind
	}
	return notColumn
}

// typeName returns the name of the local type t refers to through pointers,
// slices, type arguments and type aliases (type A = Base), or "" when it
// refers to none (a type from another package, or an alias of one).
func (d *typeDecls) typeName(t ast.Expr) string {
	name := baseIdent(t)
	for {
		target, ok := d.aliases[name]
		if !ok {
			return name
		}
		name = baseIdent(target)
	}
}

// unalias returns the type an alias field type stands for, following alias
// chains (*A with type A = common.Base gives common.Base); any other type is
// returned as is.
func (d *typeDecls) unalias(t ast.Expr) ast.Expr {
	for {
		x := t
		if star, ok := x.(*ast.StarExpr); ok {
			x = star.X
		}
		id, ok := x.(*ast.Ident)
		if !ok {
			return t
		}
		target, ok := d.aliases[id.Name]
		if !ok {
			return t
		}
		t = target
	}
}

// aliasLoops reports whether following the alias name never reaches a type
// that isn't an alias.
func (d *typeDecls) aliasLoops(name string) bool {
	seen := map[string]bool{}
	for {
		if seen[name] {
			return true
		}
		seen[name] = true
		target, ok := d.aliases[name]
		if !ok {
			return false
		}
		name = baseIdent(target)
	}
}

// baseIdent returns the name of the local type a field or receiver type refers
// to through pointers, slices and type arguments ("" for anything else).
func baseIdent(t ast.Expr) string {
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ArrayType:
			t = x.Elt
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}
