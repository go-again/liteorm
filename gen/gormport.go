package gen

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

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
// can only approximate, such as a create-only write. Two things the porter
// rewrites or flags specially: the gorm.DeletedAt field type (rewritten to
// sql.NullTime + a soft_delete tag) and the gorm.Model embed (reported with the
// suggested explicit fields).
//
// A ported model has no gorm tags left, apart from a field that keeps its gorm
// tag for a setting the orm tag can't carry: an index where: predicate, or a
// value containing a comma (type:decimal(10,2), default:'a,b'). Such a field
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
// A top-level struct counts as a model when it carries a gorm tag, embeds
// gorm.Model, has a gorm.DeletedAt or ID field, embeds anonymously a struct that
// does (type APIUser struct{ Base; … }), or is the type of a relation field of
// another model. An embed through a type alias (type Alias = Base) is an embed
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

	var notes []Note
	edits := map[string][]edit{}
	var rewroteType []string // files whose gorm.DeletedAt fields became sql.NullTime
	pos := func(p token.Pos) string {
		pp := fset.Position(p)
		if pp.Filename == "" {
			return fmt.Sprintf("%d:%d", pp.Line, pp.Column)
		}
		return fmt.Sprintf("%s:%d:%d", pp.Filename, pp.Line, pp.Column)
	}
	// addEdit records an edit of the file holding position at.
	addEdit := func(at token.Pos, start, end int, text string) {
		file := fset.Position(at).Filename
		edits[file] = append(edits[file], edit{start, end, text})
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	decls := collectTypes(parsed)

	for _, f := range parsed {
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			model, isModel := decls.models[st]
			_, isMixin := decls.mixins[st]
			for _, field := range st.Fields.List {
				if len(field.Names) == 0 { // embedded
					if decls.isGormType(field.Type, "Model") {
						notes = append(notes, Note{pos(field.Pos()),
							`replace embedded gorm.Model with explicit fields: ID int64; ` +
								`CreatedAt time.Time ` + "`" + `orm:"created_at,autocreatetime"` + "`" + `; ` +
								`UpdatedAt time.Time ` + "`" + `orm:"updated_at,autoupdatetime"` + "`" + `; ` +
								`DeletedAt sql.NullTime ` + "`" + `orm:"deleted_at,soft_delete"` + "`"})
					}
					continue
				}
				fieldName := field.Names[0].Name

				softDelete := false
				if decls.isGormType(field.Type, "DeletedAt") {
					addEdit(field.Pos(), off(field.Type.Pos()), off(field.Type.End()), "sql.NullTime")
					softDelete = true
					if file := fset.Position(field.Pos()).Filename; !slices.Contains(rewroteType, file) {
						rewroteType = append(rewroteType, file)
					}
					msg := `field type gorm.DeletedAt rewritten to sql.NullTime (ensure the "database/sql" import is present)`
					if id, ok := field.Type.(*ast.Ident); ok {
						msg = fmt.Sprintf(`field type %s (= gorm.DeletedAt) rewritten to sql.NullTime (ensure the "database/sql" import is present; remove the alias %s once nothing else uses it)`, id.Name, id.Name)
					}
					notes = append(notes, Note{pos(field.Type.Pos()), msg})
				}

				gormContent, hasGorm := "", false
				if field.Tag != nil {
					if raw, uerr := strconv.Unquote(field.Tag.Value); uerr == nil {
						gormContent, hasGorm = reflect.StructTag(raw).Lookup("gorm")
					}
				}
				if !hasGorm && !softDelete {
					if isModel || isMixin {
						e, ns := nameUntagged(model, st, field, decls)
						if e != "" {
							addEdit(field.Pos(), off(field.Type.End()), off(field.End()), " "+rewriteTag(field.Tag, e))
						}
						for _, m := range ns {
							notes = append(notes, Note{pos(field.Pos()), m})
						}
					}
					continue
				}
				// Some gorm settings have no orm-tag form, and dropping them would
				// change the schema; such a field keeps its gorm tag, which the orm
				// package reads natively (see gormTagKept).
				if reason := gormTagKept(gormContent); reason != "" && !softDelete {
					notes = append(notes, Note{pos(field.Pos()), fmt.Sprintf("kept the gorm tag on %s: %s", fieldName, reason)})
					continue
				}

				ormContent, ns := portGormContent(fieldName, gormContent, softDelete)
				if isModel && ormContent != "-" && !explicitRelationKeys(gormContent) {
					if fk := relationFK(model, st, field, decls); fk != "" {
						ormContent += ",fk:" + fk
					}
				}
				for _, m := range ns {
					notes = append(notes, Note{pos(field.Pos()), m})
				}
				newTag := rewriteTag(field.Tag, ormContent)
				switch {
				case field.Tag != nil:
					addEdit(field.Pos(), off(field.Tag.Pos()), off(field.Tag.End()), newTag)
				case newTag != "": // soft_delete from type, no prior tag
					addEdit(field.Pos(), off(field.Type.End()), off(field.Type.End()), " "+newTag)
				}
			}
			return true
		})
	}

	for _, m := range decls.tableNameMethods() {
		addEdit(m.after, off(m.after), off(m.after), m.text)
		notes = append(notes, Note{pos(m.after), m.note})
	}
	for _, n := range slices.Concat(decls.tableNameNotes(), decls.unseenEmbedNotes()) {
		notes = append(notes, Note{pos(n.at), n.msg})
	}
	// A type declared in two files (build-tagged variants) can only be ported
	// as one of them: the later declaration wins and the earlier is left alone.
	for _, dup := range decls.dups {
		first, second := fset.Position(dup.earlier), fset.Position(dup.later)
		msg := fmt.Sprintf("type %s is declared twice; the porter classified it by the later declaration and left the earlier one unported", dup.name)
		if first.Filename != second.Filename {
			msg = fmt.Sprintf("type %s is declared in both %s and %s (build-tagged variants?); the porter classified it by the declaration in %s and left the one in %s unported: port each variant on its own",
				dup.name, first.Filename, second.Filename, second.Filename, first.Filename)
		}
		notes = append(notes, Note{pos(dup.earlier), msg})
	}

	if len(rewroteType) > 0 {
		target := "the result"
		if rewroteType[0] != "" {
			target = strings.Join(rewroteType, ", ")
		}
		notes = append(notes, Note{"imports",
			"run `goimports -w` on " + target + ": gorm.io/gorm is likely now unused and database/sql is required"})
	}

	outs := make(map[string][]byte, len(files))
	for _, name := range names {
		out := append([]byte(nil), files[name]...)
		fe := edits[name]
		sort.Slice(fe, func(i, j int) bool { return fe[i].start > fe[j].start })
		for _, e := range fe {
			out = append(out[:e.start:e.start], append([]byte(e.text), out[e.end:]...)...)
		}
		// Re-gofmt so the rewritten tags realign; fall back to the raw bytes if
		// the edits somehow produced unformattable source (they shouldn't).
		if formatted, ferr := format.Source(out); ferr == nil {
			out = formatted
		}
		outs[name] = out
	}
	return outs, notes, nil
}

// portGormContent translates one gorm tag's content into orm tag content,
// supplying GORM's column name for fieldName when the tag gives none. A tag that
// reduces to nothing is dropped when liteorm's default name equals GORM's.
func portGormContent(fieldName, gormContent string, softDelete bool) (string, []string) {
	var column string
	var opts []string
	var notes []string
	var perm permissions
	add := func(o string) { opts = append(opts, o) }

	for part := range strings.SplitSeq(gormContent, ";") {
		k, v, hasV := strings.Cut(strings.TrimSpace(part), ":")
		v = strings.TrimSpace(v)
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "check" {
			if name, expr, named := gormCheckName(v); named {
				v = expr
				notes = append(notes, fmt.Sprintf("dropped the check constraint name %q: the orm tag declares an unnamed CHECK", name))
			}
		}
		if verbatimKeys[key] && strings.Contains(v, ",") {
			notes = append(notes, fmt.Sprintf("dropped gorm tag key %q: its value contains a comma, which the comma-separated orm tag can't carry (declare it in a migration)", key+":"+v))
			continue
		}
		switch key {
		case "":
		case "-":
			switch strings.ToLower(v) {
			case "", "-", "all":
				return "-", notes
			case "migration":
				add("nomigrate")
			default:
				notes = append(notes, fmt.Sprintf("dropped unsupported gorm tag key %q", "-:"+v))
			}
		case "column":
			column = v
		case "primarykey", "primary_key":
			add("pk")
		case "autoincrement":
			add("autoincrement")
		case "unique":
			add("unique")
		case "uniqueindex", "index":
			o, dropped := portGormIndex(strings.ToLower(strings.TrimSpace(k)) == "uniqueindex", v)
			add(o)
			for _, d := range dropped {
				notes = append(notes, fmt.Sprintf("dropped unsupported gorm index option %q (declare that index in a migration)", d))
			}
		case "not null", "notnull":
			add("notnull")
		case "default":
			add("default:" + v)
		case "type":
			add("type:" + v)
		case "size":
			add("size:" + v)
		case "check":
			add("check:" + v)
		case "serializer", "codec":
			add("codec:" + v)
		case "autocreatetime":
			add("autocreatetime")
		case "autoupdatetime":
			add("autoupdatetime")
		case "embedded":
			add("embedded")
		case "embeddedprefix":
			add("embeddedprefix:" + v)
		case "many2many":
			add("m2m:" + v)
		case "foreignkey":
			add("fk:" + v)
		case "references":
			add("references:" + v)
		case "joinforeignkey":
			add("joinfk:" + v)
		case "joinreferences":
			add("joinref:" + v)
		case "->":
			perm.read, perm.readValue = true, v
		case "<-":
			perm.write, perm.writeValue = true, v
		default:
			kept := strings.ToLower(strings.TrimSpace(k))
			if hasV {
				kept += ":" + v
			}
			notes = append(notes, fmt.Sprintf("dropped unsupported gorm tag key %q", kept))
		}
	}
	permOpts, permNote := perm.port()
	opts = append(opts, permOpts...)
	if permNote != "" {
		notes = append(notes, permNote)
	}
	if softDelete {
		add("soft_delete")
	}
	if column == "" {
		column = scan.GormNaming.Column(fieldName)
		if len(opts) == 0 && column == scan.NativeNaming.Column(fieldName) {
			return "", notes // tag reduces to the default-derived column; drop it
		}
	}
	return strings.Join(append([]string{column}, opts...), ","), notes
}

// verbatimKeys are the gorm tag keys whose value the port copies into the orm
// tag as is. The orm tag separates its options with commas, so such a value
// containing a comma can't be ported. Index values are absent: their commas
// separate gorm's own index options, which the port translates one by one.
var verbatimKeys = map[string]bool{
	"column": true, "default": true, "type": true, "size": true, "check": true,
	"serializer": true, "codec": true, "embeddedprefix": true, "many2many": true,
	"foreignkey": true, "references": true, "joinforeignkey": true, "joinreferences": true,
}

// gormCheckName splits gorm's named check form, check:<name>,<expr>, where the
// name is ASCII letters, digits, '_' and '-'. named is false for a plain expression,
// which gorm reads whole even when it contains commas.
func gormCheckName(v string) (name, expr string, named bool) {
	name, expr, ok := strings.Cut(v, ",")
	if !ok || !isCheckName(name) {
		return "", v, false
	}
	return name, expr, true
}

func isCheckName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '_' && r != '-' && (r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
}

// gormTagKept reports why a field keeps its gorm tag instead of being ported,
// or "" when it is ported. A field keeps it when it carries a setting the orm
// tag can't express and dropping it would change the schema: an index where:
// predicate (a partial unique index would become a stricter full one) or a
// type, default or other copied value containing a comma (decimal(10,2)). The
// orm package reads both from the gorm tag. A field is ported regardless when
// an index option the orm package rejects in either tag (length, sort:desc, …)
// rules out keeping its gorm tag; the port drops that option and any
// comma-bearing value with a note.
func gormTagKept(gormContent string) string {
	var dropped, commas []string
	for part := range strings.SplitSeq(gormContent, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), ":")
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch {
		case k == "index" || k == "uniqueindex":
			_, d := portGormIndex(false, v)
			dropped = append(dropped, d...)
		case k == "check":
			// A named check whose expression has a comma has no form the orm
			// package reads; the port drops it.
			if _, _, named := gormCheckName(v); !named && strings.Contains(v, ",") {
				commas = append(commas, k)
			}
		case verbatimKeys[k] && strings.Contains(v, ","):
			commas = append(commas, k)
		}
	}
	if slices.ContainsFunc(dropped, func(opt string) bool {
		k, _, _ := strings.Cut(opt, ":")
		return !strings.EqualFold(strings.TrimSpace(k), "where")
	}) {
		return ""
	}
	var reasons []string
	if len(dropped) > 0 {
		reasons = append(reasons, "its where: index predicate has no orm-tag form")
	}
	switch len(commas) {
	case 0:
	case 1:
		reasons = append(reasons, "its "+commas[0]+": value contains a comma, which the comma-separated orm tag can't carry")
	default:
		reasons = append(reasons, "its "+strings.Join(commas, ":, ")+": values contain commas, which the comma-separated orm tag can't carry")
	}
	return strings.Join(reasons, "; ")
}

// permissions are a field's gorm read (->) and write (<-) permission settings.
type permissions struct {
	read, write           bool
	readValue, writeValue string
}

// port returns the orm options giving the field gorm's permissions, plus a
// note when the orm tag can't express them exactly. gorm reads them so: ->
// makes a field read-only and ->:false also unreadable; <- then grants create
// and update again, and <-:<v> grants only those of create and update that v
// names, so <-:false grants neither. The orm tag has no create-only or
// update-only form; such a field is written on both.
func (p permissions) port() (opts []string, note string) {
	readable, creatable, updatable := true, true, true
	if p.read {
		readable = !strings.EqualFold(p.readValue, "false")
		creatable, updatable = false, false
	}
	if p.write {
		creatable, updatable = true, true
		if p.writeValue != "" {
			creatable = strings.Contains(p.writeValue, "create")
			updatable = strings.Contains(p.writeValue, "update")
		}
	}
	if !creatable && !updatable {
		opts = append(opts, "readonly")
	}
	if !readable {
		opts = append(opts, "writeonly")
	}
	switch {
	case creatable && !updatable:
		note = "gorm's <-:" + p.writeValue + " is written on create only; the orm tag has no create-only form, so the ported field is written on create and update"
	case updatable && !creatable:
		note = "gorm's <-:" + p.writeValue + " is written on update only; the orm tag has no update-only form, so the ported field is written on create and update"
	case !readable && !creatable:
		note = "gorm neither reads nor writes a field tagged ->:false that no <- makes writable; ported as readonly,writeonly (add <- or <-:create to the gorm tag before porting to have it written)"
	}
	return opts, note
}

// portGormIndex translates one gorm index entry ("[<name>][,<option>...]") into
// the orm-tag form: unique / index for an unnamed index, else
// index:<name>[:<priority>] or uniqueindex:<name>[:<priority>]. The unique and
// class:UNIQUE options make it a unique index; options the orm tag cannot carry
// (where, expression, length, …) are returned as dropped.
func portGormIndex(unique bool, v string) (opt string, dropped []string) {
	parts := strings.Split(v, ",")
	name, priority := strings.TrimSpace(parts[0]), ""
	for _, p := range parts[1:] {
		k, pv, _ := strings.Cut(strings.TrimSpace(p), ":")
		pv = strings.TrimSpace(pv)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "":
		case "priority":
			priority = pv
		case "unique":
			unique = true
		case "class":
			if strings.EqualFold(pv, "unique") {
				unique = true
			} else {
				dropped = append(dropped, strings.TrimSpace(p))
			}
		case "sort":
			if !strings.EqualFold(pv, "asc") {
				dropped = append(dropped, strings.TrimSpace(p))
			}
		default:
			dropped = append(dropped, strings.TrimSpace(p))
		}
	}
	switch {
	case name == "" && unique:
		return "unique", dropped
	case name == "":
		return "index", dropped
	}
	opt = "index:" + name
	if unique {
		opt = "uniqueindex:" + name
	}
	if priority != "" {
		opt += ":" + priority
	}
	return opt, dropped
}

// rewriteTag rebuilds the raw struct-tag literal (with backticks), replacing the
// gorm key with orm:"ormContent" and preserving any other keys (json, …). When
// ormContent is empty the gorm key is dropped.
func rewriteTag(tag *ast.BasicLit, ormContent string) string {
	var inner string
	if tag != nil {
		inner, _ = strconv.Unquote(tag.Value)
	}
	out := make([]string, 0, 4)
	wroteOrm := false
	for _, p := range parseStructTagPairs(inner) {
		switch p.key {
		case "gorm":
			if ormContent != "" {
				out = append(out, fmt.Sprintf("orm:%q", ormContent))
				wroteOrm = true
			}
		default:
			out = append(out, fmt.Sprintf("%s:%q", p.key, p.value))
			if p.key == "orm" {
				wroteOrm = true
			}
		}
	}
	if !wroteOrm && ormContent != "" {
		out = append(out, fmt.Sprintf("orm:%q", ormContent))
	}
	if len(out) == 0 {
		return ""
	}
	return "`" + strings.Join(out, " ") + "`"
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

// isGormType reports whether t is gorm.<name>, written directly or through a
// local alias (type M = gorm.Model).
func (d *typeDecls) isGormType(t ast.Expr, name string) bool {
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
	return ok && pkg.Name == "gorm" && sel.Sel.Name == name
}

// typeDecls indexes the file's top-level struct declarations for model
// detection and TableName emission.
type typeDecls struct {
	structs   map[string]*ast.TypeSpec // top-level struct types, by name
	others    map[string]bool          // top-level non-struct types (scalar candidates)
	declEnd   map[string]token.Pos     // end of the declaration holding each struct
	models    map[*ast.StructType]string
	mixins    map[*ast.StructType]string   // structs flattened into another (anonymous or `embedded`)
	embedders map[string][]string          // struct -> the structs that embed it anonymously
	blocked   []string                     // models or model-like structs embedded anonymously
	adds      map[string]bool              // memo for addsTableName
	imports   map[string]map[string]string // struct -> its file's imports, local name -> path
	hasMethod map[string]bool              // types with a TableName method in the ported source
	aliases   map[string]ast.Expr          // type aliases (type A = B), by name -> target type
	declared  map[string]token.Pos         // every top-level type, by name -> its (last) declaration
	dups      []dupType                    // type names declared more than once
}

// dupType is a type name declared twice: the earlier and the later declaration.
type dupType struct {
	name           string
	earlier, later token.Pos
}

func collectTypes(files []*ast.File) *typeDecls {
	d := &typeDecls{
		structs: map[string]*ast.TypeSpec{}, others: map[string]bool{},
		declEnd: map[string]token.Pos{}, models: map[*ast.StructType]string{},
		mixins: map[*ast.StructType]string{}, embedders: map[string][]string{},
		hasMethod: map[string]bool{}, adds: map[string]bool{},
		imports: map[string]map[string]string{}, aliases: map[string]ast.Expr{},
		declared: map[string]token.Pos{},
	}
	var receivers []string // types declaring TableName, possibly through an alias
	for _, f := range files {
		imports := fileImports(f)
		for _, decl := range f.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					ts := spec.(*ast.TypeSpec)
					if prev, ok := d.declared[ts.Name.Name]; ok {
						d.dups = append(d.dups, dupType{ts.Name.Name, prev, ts.Pos()})
					}
					d.declared[ts.Name.Name] = ts.Pos()
					if ts.Assign.IsValid() {
						d.aliases[ts.Name.Name] = ts.Type
						continue
					}
					if _, ok := ts.Type.(*ast.StructType); ok {
						d.structs[ts.Name.Name] = ts
						d.declEnd[ts.Name.Name] = decl.End()
						d.imports[ts.Name.Name] = imports
					} else {
						d.others[ts.Name.Name] = true
					}
				}
			case *ast.FuncDecl:
				if decl.Name.Name == "TableName" && decl.Recv != nil && len(decl.Recv.List) == 1 {
					if name := baseIdent(decl.Recv.List[0].Type); name != "" {
						receivers = append(receivers, name)
					}
				}
			}
		}
	}
	// Drop alias chains that never end (invalid Go, but parseable), so following
	// an alias always terminates; then credit a method declared through an
	// alias (func (A) TableName() with type A = Base) to the aliased type.
	for name := range d.aliases {
		if d.aliasLoops(name) {
			delete(d.aliases, name)
		}
	}
	for _, r := range receivers {
		d.hasMethod[d.typeName(&ast.Ident{Name: r})] = true
	}
	// A struct flattened into another (an anonymous embed or an `embedded`
	// field) is a mixin: its fields are columns of the outer struct. Only an
	// anonymous embed promotes methods, so only a struct embedded anonymously
	// can't carry a TableName — it would rename every struct embedding it. A
	// struct stored only through a serializer or codec is a value, not a model.
	serialized := map[string]bool{}
	for _, outer := range sortedStructNames(d) {
		for _, field := range d.structs[outer].Type.(*ast.StructType).Fields.List {
			name := d.typeName(field.Type)
			ref, ok := d.structs[name]
			if !ok {
				continue
			}
			switch fieldUse(field) {
			case useEmbedded:
				d.mixins[ref.Type.(*ast.StructType)] = name
				if len(field.Names) == 0 && !slices.Contains(d.embedders[name], outer) {
					d.embedders[name] = append(d.embedders[name], outer)
				}
			case useSerialized:
				serialized[name] = true
			}
		}
	}
	// Seed with structs that look like GORM models — directly or through a struct
	// they embed anonymously (type APIUser struct{ Base; … } with Base holding
	// the ID) — leaving out structs that are themselves embedded anonymously or
	// only serialized. Then add every struct a model references through a
	// relation field, until nothing changes; a relation target is a table even
	// when it is also embedded somewhere.
	traits := map[string]bool{}
	var hasTraits func(name string, seen map[string]bool) bool
	hasTraits = func(name string, seen map[string]bool) bool {
		if v, ok := traits[name]; ok {
			return v
		}
		if seen[name] {
			return false
		}
		seen[name] = true
		st := d.structs[name].Type.(*ast.StructType)
		v := d.looksLikeGormModel(st)
		for _, field := range st.Fields.List {
			if v {
				break
			}
			if emb := d.typeName(field.Type); len(field.Names) == 0 && d.structs[emb] != nil {
				v = hasTraits(emb, seen)
			}
		}
		traits[name] = v
		return v
	}
	for name, ts := range d.structs {
		if len(d.embedders[name]) == 0 && !serialized[name] && hasTraits(name, map[string]bool{}) {
			d.models[ts.Type.(*ast.StructType)] = name
		}
	}
	for changed := true; changed; {
		changed = false
		for st := range d.models {
			for _, field := range st.Fields.List {
				name := d.typeName(field.Type)
				ref, ok := d.structs[name]
				if !ok || fieldUse(field) != useRelation {
					continue
				}
				rst := ref.Type.(*ast.StructType)
				if _, seen := d.models[rst]; !seen {
					d.models[rst] = name
					changed = true
				}
			}
		}
	}
	// A struct embedded anonymously that is also a table (a relation target) or
	// looks like one gets no TableName; tableNameMethods reports it instead.
	for _, name := range sortedStructNames(d) {
		if len(d.embedders[name]) == 0 {
			continue
		}
		if _, isModel := d.models[d.structs[name].Type.(*ast.StructType)]; isModel || hasTraits(name, map[string]bool{}) {
			d.blocked = append(d.blocked, name)
		}
	}
	return d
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
	if field.Tag == nil {
		return useRelation
	}
	raw, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return useRelation
	}
	tag := reflect.StructTag(raw)
	if g, ok := tag.Lookup("gorm"); ok {
		m := scan.ParseGormTag(g)
		if _, ok := m["embedded"]; ok {
			return useEmbedded
		}
		if _, ok := m["serializer"]; ok {
			return useSerialized
		}
		if _, ok := m["codec"]; ok {
			return useSerialized
		}
	}
	if o, ok := tag.Lookup("orm"); ok {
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
	for _, name := range sortedModelNames(d) {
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
	_, isModel := d.models[d.structs[name].Type.(*ast.StructType)]
	v := isModel && d.needsTableName(name) && d.inheritedTableName(name) == ""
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
			for _, field := range d.structs[n].Type.(*ast.StructType).Fields.List {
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
// through an anonymous embed, and a struct embedded anonymously that is also a
// table (a relation target) or looks like a model, where a method of its own
// would be promoted into a struct embedding it.
func (d *typeDecls) tableNameNotes() []posNote {
	var notes []posNote
	for _, name := range sortedModelNames(d) {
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
		if _, isModel := d.models[d.structs[name].Type.(*ast.StructType)]; isModel {
			msg = fmt.Sprintf("%s is a table (a relation target) and is also embedded anonymously in %s, so no TableName() was added for it (a struct embedding it without a TableName() of its own would inherit the method); GORM named its table %q: use orm.UseNamingStrategy(orm.GormNaming), or add %s.TableName() by hand once every struct embedding it declares its own", name, in, gormTable, name)
		}
		notes = append(notes, posNote{d.structs[name].Pos(), msg})
	}
	return notes
}

// unseenEmbedNotes reports each anonymous embed of a type declared outside the
// ported files (gorm.Model aside, which is reported on its own). The porter
// can't tell whether it carries model traits, columns or a TableName, any of
// which changes how the embedding struct ports.
func (d *typeDecls) unseenEmbedNotes() []posNote {
	var notes []posNote
	for _, name := range sortedStructNames(d) {
		for _, field := range d.structs[name].Type.(*ast.StructType).Fields.List {
			if len(field.Names) != 0 {
				continue
			}
			if d.isGormType(field.Type, "Model") {
				continue
			}
			if id := d.typeName(field.Type); id != "" && (d.structs[id] != nil || d.others[id] || isBasicType(id)) {
				continue
			}
			if d.fromStdlib(name, field.Type) {
				continue // sync.Mutex and the like: never a model
			}
			emb := types.ExprString(field.Type)
			if target := d.unalias(field.Type); target != field.Type {
				emb += " (= " + types.ExprString(target) + ")"
			}
			var msg string
			switch _, isModel := d.models[d.structs[name].Type.(*ast.StructType)]; {
			case d.addsTableName(name):
				msg = fmt.Sprintf("%s embeds %s, which is not among the ported files: if %s declared TableName() under GORM, %s inherited it, so remove the TableName() added for %s; port its file too (PortPackage) to have its fields named", name, emb, emb, name, name)
			case isModel:
				msg = fmt.Sprintf("%s embeds %s, which is not among the ported files: port its file too (PortPackage) to have its fields named, and check whether it declared TableName() under GORM", name, emb)
			default:
				msg = fmt.Sprintf("%s embeds %s, which is not among the ported files: if %s carries a primary key or gorm tags, %s is a model; port its file too (PortPackage), or check %s's untagged column fields by hand", name, emb, emb, name, name)
				if !d.hasMethod[name] && d.structs[name].TypeParams == nil && scan.GormNaming.Table(name) != scan.NativeNaming.Column(name) {
					msg += fmt.Sprintf(" and add TableName() returning %q unless %s declared one under GORM", scan.GormNaming.Table(name), emb)
				}
			}
			notes = append(notes, posNote{field.Pos(), msg})
		}
	}
	return notes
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

func sortedStructNames(d *typeDecls) []string {
	names := slices.Collect(maps.Keys(d.structs))
	sort.Slice(names, func(i, j int) bool { return d.structs[names[i]].Pos() < d.structs[names[j]].Pos() })
	return names
}

func sortedModelNames(d *typeDecls) []string {
	names := make([]string, 0, len(d.models))
	for _, name := range d.models {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return d.structs[names[i]].Pos() < d.structs[names[j]].Pos() })
	return names
}

// looksLikeGormModel reports whether a struct carries a gorm tag, embeds
// gorm.Model, or has a gorm.DeletedAt or ID field.
func (d *typeDecls) looksLikeGormModel(st *ast.StructType) bool {
	for _, field := range st.Fields.List {
		if d.isGormType(field.Type, "Model") || d.isGormType(field.Type, "DeletedAt") {
			return true
		}
		if field.Tag != nil {
			if raw, err := strconv.Unquote(field.Tag.Value); err == nil {
				if _, ok := reflect.StructTag(raw).Lookup("gorm"); ok {
					return true
				}
			}
		}
		for _, n := range field.Names {
			if n.Name == "ID" {
				return true
			}
		}
	}
	return false
}

// nameUntagged returns the orm tag content for an untagged field of model, or of
// a mixin flattened into one when model is "" (empty when none is needed), plus
// any notes: GORM's column name when it
// differs from liteorm's default, or for a relation field the foreign key GORM
// uses when liteorm would infer another. A field that already has an orm or db
// tag keeps it.
func nameUntagged(model string, st *ast.StructType, field *ast.Field, d *typeDecls) (string, []string) {
	if len(field.Names) == 0 {
		return "", nil
	}
	if field.Tag != nil {
		if raw, err := strconv.Unquote(field.Tag.Value); err == nil {
			tag := reflect.StructTag(raw)
			if _, ok := tag.Lookup("orm"); ok {
				return "", nil
			}
			if _, ok := tag.Lookup("db"); ok {
				return "", nil
			}
		}
	}
	if model != "" { // a mixin has no relations of its own to key
		if fk := relationFK(model, st, field, d); fk != "" {
			return "fk:" + fk, nil
		}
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

// relationFK returns the foreign-key column GORM uses for a relation field of
// model whose target is a struct declared in the file, when it differs from the
// key liteorm infers for the ported (natively named) model; else "". GORM keys a
// belongs-to on the owner's <Field>ID field and a has-one or has-many on the
// target's <Owner>ID field.
func relationFK(model string, st *ast.StructType, field *ast.Field, d *typeDecls) string {
	if len(field.Names) != 1 {
		return ""
	}
	target := d.typeName(field.Type)
	if d.structs[target] == nil || columnKind(field.Type, d) == scalarColumn {
		return ""
	}
	if _, slice := field.Type.(*ast.ArrayType); !slice {
		// belongs-to when the owner declares <Field>ID, as GORM decides it
		if hasField(st, field.Names[0].Name+"ID") {
			gormFK := scan.GormNaming.Column(field.Names[0].Name + "ID")
			if gormFK != scan.NativeNaming.Column(target)+"_id" {
				return gormFK
			}
			return ""
		}
	}
	gormFK := scan.GormNaming.Column(model + "ID")
	if gormFK != scan.NativeNaming.Column(model)+"_id" {
		return gormFK
	}
	return ""
}

// explicitRelationKeys reports whether a gorm tag already decides a relation's
// keys (foreignKey, many2many, polymorphic), so no inferred key is added.
func explicitRelationKeys(gormContent string) bool {
	g := scan.ParseGormTag(gormContent)
	for _, k := range []string{"foreignkey", "many2many", "polymorphic"} {
		if _, ok := g[k]; ok {
			return true
		}
	}
	return false
}

func hasField(st *ast.StructType, name string) bool {
	for _, f := range st.Fields.List {
		for _, n := range f.Names {
			if n.Name == name {
				return true
			}
		}
	}
	return false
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
		case isBasicType(t.Name), d.others[t.Name]:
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

func isBasicType(name string) bool {
	switch name {
	case "string", "bool", "byte", "rune", "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
		return true
	}
	return false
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
