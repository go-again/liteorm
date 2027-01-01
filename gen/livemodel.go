package gen

import (
	"cmp"
	"context"
	"fmt"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/livetable"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// describer is a dialect that tells the whole type of a column, and spells it in one way.
// Every dialect of LiteORM's is one.
type describer interface {
	DeclaredTypesQuery(table string) string
	SpellType(sqlType string) string
}

// liveType is the type of a column of a live table.
type liveType struct {
	name      string
	generates bool // the database numbers the column
}

// declaredTypes returns the types of the columns of table by name, and nil on a dialect that
// doesn't tell them.
func declaredTypes(ctx context.Context, sess liteorm.Session, table string) (map[string]liveType, error) {
	d, ok := sess.Dialect().(describer)
	if !ok {
		return nil, nil
	}
	rows, err := sess.Query(ctx, d.DeclaredTypesQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	types := map[string]liveType{}
	for rows.Next() {
		var name, typ string
		var generates int64
		if err := rows.Scan(&name, &typ, &generates); err != nil {
			return nil, err
		}
		types[name] = liveType{d.SpellType(typ), generates != 0}
	}
	return types, rows.Err()
}

// describe gives the fields of m, which has the columns and keys of its table and the types
// of declaredType, the types and indexes of the table that their tags can say, and notes the
// others. info has what the database tells of each column. A struct with the tags is compared
// with the table as orm.Diff does it, and whatever differs is taken back.
func (m *Model) describe(ctx context.Context, sess liteorm.Session, info map[string]orm.ColumnInfo) error {
	types, err := declaredTypes(ctx, sess, m.Table)
	if err != nil {
		return err
	}
	defaults, err := liveDefaults(ctx, sess, m.Table, info)
	if err != nil {
		return err
	}
	m.addColumns(sess.Dialect(), types, info, defaults)
	bound := m.sqlTypes
	if len(types) > 0 {
		m.sqlTypes = nil
	}
	if _, ok := sess.Dialect().(dialect.IndexDefinitionIntrospector); ok {
		live, err := livetable.Indexes(ctx, sess, m.Table)
		if err != nil {
			return err
		}
		m.addIndexes(sess.Dialect(), live, info)
	}
	fit, problem, err := m.compare(ctx, sess)
	if err != nil {
		return err
	}
	if problem != nil { // such as a column no tag can name, which WriteModels reports
		m.forget(bound)
		return nil
	}
	m.addTypes(sess.Dialect(), types, fit)
	for {
		if fit, problem, err = m.compare(ctx, sess); err != nil {
			return err
		} else if problem != nil {
			m.forget(bound)
			m.problem = problem.Error()
			return nil
		}
		before := len(m.indexes)
		m.indexes = slices.DeleteFunc(m.indexes, func(ix index) bool {
			differs, ok := fit.Differ[strings.ToLower(ix.name)]
			if ok {
				m.indexNotes = append(m.indexNotes, note{ix.live, differs})
			}
			return ok
		})
		if len(m.indexes) == before {
			return nil
		}
	}
}

// forget takes the types and indexes of the table back, but for the types in bound.
func (m *Model) forget(bound map[string]string) {
	m.sqlTypes, m.indexes, m.typeNotes, m.indexNotes = bound, nil, nil, nil
}

// note says why the tags leave out an index or the type of a column.
type note struct{ name, why string }

// constantDefault matches a default that is the same number for every row, as the catalogs
// write it: 0, ((0)), '0'::bigint.
var constantDefault = regexp.MustCompile(`^[('\s]*-?\d+[)'\s]*(::\w+)?\)*$`)

// addColumns records which columns of m are NOT NULL, what the tags have of the defaults, and
// whether the program numbers the key, which only a column in types tells.
func (m *Model) addColumns(d dialect.Dialect, types map[string]liveType, info map[string]orm.ColumnInfo, defaults map[string]liveDefault) {
	for _, f := range m.Fields {
		c := info[f.Column]
		live, known := types[f.Column]
		def, hasDefault := defaults[f.Column]
		if m.autoKey(f) && known && !live.generates && (!hasDefault || constantDefault.MatchString(def.text)) {
			m.noAuto = true
		}
		// The column of a new table is a plain one where this one is computed, and an insert
		// leaves it out. But the server fills a ROWVERSION there too.
		if c.NotNull && !m.keys[f.Column] && (!m.computed[f.Column] || live.name == "rowversion") {
			if m.notNull == nil {
				m.notNull = map[string]bool{}
			}
			m.notNull[f.Column] = true
		}
		if !hasDefault || live.generates || m.computed[f.Column] {
			continue
		}
		if s, ok := d.(describer); ok && known && !m.autoKey(f) {
			if value, ok := defaultOption(s, f, live.name, def); ok {
				if m.defaults == nil {
					m.defaults = map[string]string{}
				}
				m.defaults[f.Column] = value
				continue
			}
		}
		m.defaultNotes = append(m.defaultNotes, note{f.Column, cmp.Or(def.text, "''")})
	}
}

// index is an index of the table that the tags of the model's fields declare.
type index struct {
	name string // as the tags have it
	live string // as the database has it
	livetable.Index
}

// addIndexes gives m the indexes among live that tags may be able to describe, and a note of
// each other one.
func (m *Model) addIndexes(d dialect.Dialect, live []livetable.Index, info map[string]orm.ColumnInfo) {
	taken := map[string]bool{}
	for _, l := range live {
		taken[strings.ToLower(l.Name)] = true
	}
	tagged := map[string]string{}
	for _, l := range live {
		ix := index{name: l.Name, live: l.Name, Index: l}
		if l.Constraint && !sqlgen.SchemaRules(d).AlterUniqueConstraint {
			// The server made the name up, and refuses it in a CREATE INDEX.
			ix.name = scan.FitIdentifier("ux_"+m.Table+"_"+strings.Join(l.Columns, "_"), 60)
			for base, n := ix.name, 2; taken[strings.ToLower(ix.name)]; n++ {
				ix.name = base + "_" + strconv.Itoa(n)
			}
			taken[strings.ToLower(ix.name)] = true
		}
		if l.Unique && l.Where == modelScope(d, l.Columns, info) && !besidePlain(l, live) {
			ix.Where = "" // an index without a predicate has it
		}
		why := l.Unlike
		if why == "" {
			why = m.unsayable(ix)
		}
		if other, ok := tagged[strings.ToLower(ix.name)]; ok && why == "" {
			why = "its name differs from " + other + " in letter case alone"
		}
		if why != "" {
			m.indexNotes = append(m.indexNotes, note{l.Name, why})
			continue
		}
		tagged[strings.ToLower(ix.name)] = ix.name
		m.indexes = append(m.indexes, ix)
	}
}

// modelScope returns the predicate that the unique index of a model on the columns cols has on
// d by itself, as the catalog writes it: none, but on SQL Server, where it leaves out the rows
// with a NULL in a column that can hold one.
func modelScope(d dialect.Dialect, cols []string, info map[string]orm.ColumnInfo) string {
	if !d.Features().Has(dialect.FeatUniqueNullsNotDistinct | dialect.FeatPartialIndex) {
		return ""
	}
	var conds []string
	for _, c := range cols {
		if !info[c].NotNull {
			conds = append(conds, string(d.QuoteIdent(nil, c))+" IS NOT NULL")
		}
	}
	if len(conds) == 0 {
		return ""
	}
	return "(" + strings.Join(conds, " AND ") + ")"
}

// besidePlain reports whether live has another index on the one column of l that isn't unique.
// A model leaves that one out beside a unique index without a predicate.
func besidePlain(l livetable.Index, live []livetable.Index) bool {
	return len(l.Columns) == 1 && slices.ContainsFunc(live, func(x livetable.Index) bool {
		return !x.Unique && len(x.Columns) == 1 && strings.EqualFold(x.Columns[0], l.Columns[0])
	})
}

// nullsOption returns the option that the place of NULLs in ix's key column i, which is f's,
// needs in the tag, or "" where the index of a model has them there by itself: below every
// value where the field can hold a NULL, and above otherwise.
func (m Model) nullsOption(ix index, i int, f Field) scan.IndexOptKey {
	if i >= len(ix.Nulls) || ix.Nulls[i] == "" {
		return ""
	}
	low := (ix.Nulls[i] == scan.IndexOptNullsLast) == ix.Desc[i]
	holdsNull := !m.keys[f.Column] && !m.notNull[f.Column] && (strings.HasPrefix(f.GoType, "*") || f.GoType == "[]byte")
	if low == holdsNull {
		return ""
	}
	return ix.Nulls[i]
}

// has reports whether column is in ix's key.
func (ix index) has(column string) bool { return ix.position(column) >= 0 }

// position returns the place of column in ix's key, or -1.
func (ix index) position(column string) int {
	return slices.IndexFunc(ix.Columns, func(c string) bool { return strings.EqualFold(c, column) })
}

// unsayable says why no tag can hold ix, or returns "".
func (m Model) unsayable(ix index) string {
	switch {
	case !holdable(ix.name):
		return "a tag can't hold its name"
	case ix.Where != "" && !holdable(ix.Where):
		return "a tag can't hold its predicate: " + ix.Where
	}
	for _, c := range ix.Columns {
		i := slices.IndexFunc(m.Fields, func(f Field) bool { return strings.EqualFold(f.Column, c) })
		if i < 0 {
			return "the model has no field for its column " + c
		}
		if m.autoKey(m.Fields[i]) && !plainIndexName(ix.name) {
			return "a tag on the auto-increment key can't hold its name"
		}
	}
	if ix.Where != "" && m.whereField(ix) == "" {
		return "a tag on the auto-increment key alone can't hold its predicate: " + ix.Where
	}
	return ""
}

// holdable reports whether a value of a gorm tag reads back as s, with the separators in it
// escaped: spaces around it are trimmed, and a backslash before a separator is an escape.
func holdable(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && !strings.HasSuffix(s, `\`) && !strings.Contains(s, `\,`) && !strings.Contains(s, `\;`)
}

// whereField returns the column whose field holds the predicate of ix, which one of an
// index's fields has to: the first one that isn't the auto-increment key, or "". A gorm tag
// on that key would change what an insert writes of it.
func (m Model) whereField(ix index) string {
	for _, c := range ix.Columns {
		for _, f := range m.Fields {
			if strings.EqualFold(f.Column, c) && !m.autoKey(f) {
				return f.Column
			}
		}
	}
	return ""
}

// autoKey reports whether f is the one key of m and an integer, which makes it
// auto-increment unless its tag says noauto.
func (m Model) autoKey(f Field) bool {
	return !m.noAuto && m.keys[f.Column] && len(m.keys) == 1 && (f.GoType == "int64" || f.GoType == "uint64")
}

// addTypes gives each field the type of its column in types, when the model fit compares
// would have another one there, and a note when a tag can't say it.
func (m *Model) addTypes(d dialect.Dialect, types map[string]liveType, fit livetable.Fit) {
	s, ok := d.(describer)
	if !ok {
		return
	}
	for _, f := range m.Fields {
		live, ok := types[f.Column]
		if !ok {
			continue
		}
		c := fit.Columns[f.Column]
		want, plain := live.name, s.SpellType(c.Type)
		if plain == "bigserial" { // which is a BIGINT with a sequence
			plain = "bigint"
			if live.generates {
				want = cmp.Or(map[string]string{"integer": "serial", "smallint": "smallserial"}[want], want)
			}
		}
		if want == plain {
			continue
		}
		if why := unsayableType(d, c, want); why != "" {
			m.typeNotes = append(m.typeNotes, note{f.Column, why})
			continue
		}
		if m.sqlTypes == nil {
			m.sqlTypes = map[string]string{}
		}
		m.sqlTypes[f.Column] = want
	}
}

// plainType matches the types that SQLite, which takes any words for one, reads back as they
// are written.
var plainType = regexp.MustCompile(`^[\pL_][\pL\pN_ ]*(\([\pL\pN_+., -]*\))?$`)

// unsayableType says why no tag can give the column c the type name on d, or returns "".
func unsayableType(d dialect.Dialect, c livetable.Column, name string) string {
	rowID := sqlgen.SchemaRules(d).AutoIncrementAfterPrimaryKey
	if name == "" {
		return "it has none"
	}
	if c.AutoIncrement && rowID {
		return name + ", but the database numbers only an INTEGER key"
	}
	if _, generic := scan.GenericTypeName(name, ""); generic || !holdable(name) || rowID && !plainType.MatchString(name) {
		return name + ", which a tag can't say"
	}
	return ""
}

// modelFieldTypes are the types FromDB gives a field, without the pointer.
var modelFieldTypes = map[string]reflect.Type{
	"int64": reflect.TypeFor[int64](), "uint64": reflect.TypeFor[uint64](), "float64": reflect.TypeFor[float64](), "bool": reflect.TypeFor[bool](),
	"string": reflect.TypeFor[string](), "[]byte": reflect.TypeFor[[]byte](), "time.Time": reflect.TypeFor[time.Time](),
}

// structType returns the struct type with the fields and tags of m.
func (m Model) structType() (reflect.Type, error) {
	if err := checkFields(m, true); err != nil {
		return nil, err
	}
	fields := make([]reflect.StructField, len(m.Fields))
	for i, f := range m.Fields {
		base, pointer := strings.CutPrefix(f.GoType, "*")
		t := modelFieldTypes[base]
		if t == nil || !token.IsExported(f.GoName) {
			return nil, fmt.Errorf("gen: field %s is a %s", f.GoName, f.GoType)
		}
		if pointer {
			t = reflect.PointerTo(t)
		}
		fields[i] = reflect.StructField{Name: f.GoName, Type: t, Tag: reflect.StructTag(m.tag(f))}
	}
	return reflect.StructOf(fields), nil
}

// compare compares a struct with the fields and tags of m with its table.
func (m Model) compare(ctx context.Context, sess liteorm.Session) (fit livetable.Fit, problem, err error) {
	t, problem := m.structType()
	if problem != nil {
		return fit, problem, nil
	}
	names := make([]string, len(m.indexes))
	for i, ix := range m.indexes {
		names[i] = ix.name
	}
	return livetable.Compare(ctx, sess, t, m.Table, names)
}

// tagged returns the indexes of m whose every column has a field, which are those that the
// tags declare: a program may have taken a field out of the model.
func (m Model) tagged() []index {
	return slices.DeleteFunc(slices.Clone(m.indexes), func(ix index) bool { return m.unsayable(ix) != "" })
}

// indexOptions returns the options of the tag of the given kind by which f's field takes its
// place in each index of m that has its column.
func (m Model) indexOptions(f Field, kind scan.TagKind) []string {
	var out []string
	for _, ix := range m.tagged() {
		i := ix.position(f.Column)
		if i < 0 {
			continue
		}
		var opts []string
		if !m.inFieldOrder(ix) {
			opts = append(opts, strconv.Itoa(i+1))
		}
		if ix.Desc[i] {
			opts = append(opts, scan.IndexSortDesc)
		}
		if o := m.nullsOption(ix, i, f); o != "" {
			opts = append(opts, string(o))
		}
		if ix.Prefix[i] > 0 {
			opts = append(opts, string(scan.IndexOptLength)+"="+strconv.Itoa(ix.Prefix[i]))
		}
		key := "index:"
		if kind == scan.TagORM {
			if ix.Unique {
				key = "uniqueindex:"
			}
			out = append(out, key+strings.Join(append([]string{ix.name}, opts...), ":"))
			continue
		}
		if ix.Unique {
			key = "uniqueIndex:"
		}
		for j, o := range opts {
			switch {
			case strings.Contains(o, "="):
				opts[j] = strings.Replace(o, "=", ":", 1)
			case o == scan.IndexSortDesc:
				opts[j] = string(scan.IndexOptSort) + ":" + o
			case o == string(scan.IndexOptNullsFirst), o == string(scan.IndexOptNullsLast):
			default:
				opts[j] = string(scan.IndexOptPriority) + ":" + o
			}
		}
		if ix.Where != "" && m.whereField(ix) == f.Column {
			opts = append(opts, string(scan.IndexOptWhere)+":"+ix.Where)
		}
		for j := range opts {
			opts[j] = strings.ReplaceAll(opts[j], ",", `\,`)
		}
		out = append(out, key+strings.Join(append([]string{strings.ReplaceAll(ix.name, ",", `\,`)}, opts...), ","))
	}
	return out
}

// inFieldOrder reports whether the key of ix has its columns in the order of their fields,
// in which they need no priority.
func (m Model) inFieldOrder(ix index) bool {
	next := 0
	for _, f := range m.Fields {
		if i := ix.position(f.Column); i == next {
			next++
		} else if i > next {
			return false
		}
	}
	return true
}

// needsGorm reports whether an orm tag can't hold what f's tag has to say: the comma of a
// type, a name of an index with a separator of the tag or one that reads as an option, or a
// predicate.
func (m Model) needsGorm(f Field) bool {
	if strings.Contains(m.sqlTypes[f.Column], ",") {
		return true
	}
	return slices.ContainsFunc(m.tagged(), func(ix index) bool {
		if !ix.has(f.Column) {
			return false
		}
		return !plainIndexName(ix.name) || ix.Where != "" && m.whereField(ix) == f.Column
	})
}

// plainIndexName reports whether an orm tag can hold name as that of an index: it has no
// separator of the tag and doesn't read as an option.
func plainIndexName(name string) bool {
	if _, sort := scan.ParseIndexSort(name); sort {
		return false
	}
	switch scan.IndexOptionKey(name) {
	case scan.IndexOptIncludeDeleted, scan.IndexOptNullsFirst, scan.IndexOptNullsLast:
		return false
	}
	return !strings.ContainsAny(name, ",:") && !strings.HasPrefix(strings.ToLower(name), string(scan.IndexOptLength)+"=")
}

// notes lists what the tags of m can't say, for the comment of its struct.
func (m Model) notes() []string {
	var out []string
	if m.problem != "" {
		out = append(out, "its types and indexes: "+m.problem)
	}
	for _, n := range m.typeNotes {
		out = append(out, "the type of column "+n.name+": "+n.why)
	}
	indexes := slices.Clone(m.indexNotes)
	for _, ix := range m.indexes {
		if why := m.unsayable(ix); why != "" {
			indexes = append(indexes, note{ix.live, why})
		}
	}
	slices.SortStableFunc(indexes, func(a, b note) int { return strings.Compare(a.name, b.name) })
	for _, n := range indexes {
		out = append(out, "index "+n.name+": "+n.why)
	}
	for i, s := range out {
		out[i] = oneLine(s)
	}
	return out
}

// otherDefaults lists the defaults that the tags of m leave out, for the comment of its struct.
func (m Model) otherDefaults() []string {
	var out []string
	for _, n := range m.defaultNotes {
		if slices.ContainsFunc(m.Fields, func(f Field) bool { return f.Column == n.name }) {
			out = append(out, oneLine(n.name+": "+n.why))
		}
	}
	return out
}

// oneLine returns s with every line break and other control character as its escape, so that
// it stays in a line comment.
func oneLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strconv.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
	}
	return b.String()
}
