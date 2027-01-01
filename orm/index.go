package orm

import (
	"cmp"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Index is one secondary index a model declares, resolved from its field tags
// when the schema is built. Fields that name the same index form one composite
// index; an unnamed index covers its single field.
type Index struct {
	// Name is the index name: the explicit tag name, else ux_<table>_<column>
	// (unique) or ix_<table>_<column> (non-unique) — GORM's idx_<table>_<column>
	// under GormNaming. A generated name that is too long is cut and ends in a hash of
	// the full name. A native one is the same on every backend. GORM's has up to 64
	// characters here, and on a backend that keeps fewer (see dialect.IdentifierLimiter)
	// the index is built under the shorter name GORM gives it there.
	Name string
	// Columns are the indexed columns in key order: ascending priority, ties in
	// field declaration order.
	Columns []string
	// Desc says, in step with Columns, which columns the index keeps in descending
	// order; nil when every one is ascending.
	Desc []bool
	// PrefixLengths says, in step with Columns, how many of the first characters of
	// each column the index holds, or bytes for a binary column: the length: option,
	// 0 for the whole column; nil when it is 0 for every one. Only a dialect with
	// dialect.SchemaRules.IndexPrefixLength builds the index that way. Elsewhere it holds
	// each column whole, so there a unique index accepts two values that differ only
	// past the prefix.
	PrefixLengths []int
	Unique        bool // a unique index
	// Where is an explicit partial-index predicate (raw SQL from a gorm
	// `where:` index option), empty for none.
	Where string
	// LiveRowsOnly marks a unique index on a soft-delete model: it constrains
	// only rows that are not soft-deleted (a partial index, or a functional index
	// on MySQL), so a soft-deleted row releases its unique value. The includedeleted
	// index option leaves it false: the index then covers every row.
	LiveRowsOnly bool
	// Implied marks the index soft delete adds on the soft-delete column (every
	// default read filters on it); it is not declared by a tag.
	Implied bool

	// nulls says, in step with Columns, where the tag places the NULLs of each column,
	// IndexOptNullsFirst or IndexOptNullsLast, "" where it doesn't; nil when it places none.
	nulls []scan.IndexOptKey

	full string // Name before it was shortened, when it is generated; empty when a tag gives it
}

// defaultIndexPriority is the key position of a field that gives no priority,
// so explicit priorities below it sort first and ties keep field order.
const defaultIndexPriority = 10

// indexDecl is one index membership a field's tag declares.
type indexDecl struct {
	name      string // explicit name; empty for the field's own single-column index
	composite string // what an unnamed index is named after instead of the field, gorm's composite:
	unique    bool
	priority  int
	desc      bool
	nulls     scan.IndexOptKey // where NULLs go, "" for where a typed order looks for them
	length    int              // prefix length, 0 for the whole column
	where     string

	includeDeleted bool // a unique index covers soft-deleted rows too
}

// fieldIndexDecls reads a field's index declarations from its raw tag — the orm
// tag when present, else the gorm tag — so a gorm tag may list several index
// entries on one field. Unsupported options are an error, never folded into the
// index name.
func fieldIndexDecls(sf reflect.StructField) ([]indexDecl, error) {
	kind, tag := scan.LookupTag(sf)
	switch kind {
	case scan.TagORM:
		return ormIndexDecls(sf.Name, tag)
	case scan.TagGorm:
		return gormIndexDecls(sf.Name, tag)
	}
	return nil, nil
}

// ormIndexDecls parses the orm-tag index options:
//
//	unique                                   single-column unique index
//	index                                    single-column index
//	index:[<name>][:<priority>][:asc|:desc][:nullsfirst|:nullslast][:length=<n>]  member of the named (composite) index
//	uniqueindex[:[<name>][:<priority>][:asc|:desc][:nullsfirst|:nullslast][:length=<n>][:includedeleted]]
//
// The orm tag is comma-separated, so a key position, a direction, the place of NULLs, a prefix
// length and includedeleted are attached to the index name with a colon (index:idx_cv_file:2:desc)
// rather than given as options of their own; a standalone index sub-option (priority:,
// where:, …) is an error, since it can't say which index it belongs to. With an empty
// name (index::desc) they are those of the field's own single-column index, which has
// no key positions.
func ormIndexDecls(field, tag string) ([]indexDecl, error) {
	_, opts := scan.ParseList(tag)
	var out []indexDecl
	uniq := -1
	for _, o := range scan.ParseOptions(opts) {
		switch o.Key {
		case scan.OptUnique:
			var err error
			if out, uniq, err = setUnique(field, scan.TagORM, o, out, uniq); err != nil {
				return nil, err
			}
		case scan.OptIndex, scan.OptUniqueIndex:
			d, err := parseOrmIndexValue(field, o)
			if err != nil {
				return nil, err
			}
			out = append(out, d)
		default:
			if scan.IsIndexOption(o.Raw) {
				return nil, fmt.Errorf("orm: field %s: %q is an index sub-option, which the comma-separated orm tag can't attach to an index — give a key position, a direction, the place of NULLs, a prefix length and includedeleted as index:<name>:<priority>:desc:nullslast:length=<n> (or uniqueindex:<name>:<priority>:desc:nullslast:length=<n>:includedeleted), and use the gorm tag for other index options", field, o)
			}
		}
	}
	return out, nil
}

// ormIndexLength reads part of an orm tag's index value as a prefix length,
// length=<n>. is reports whether it is one, valid or not.
func ormIndexLength(field, part string) (n int, is bool, err error) {
	key, v, ok := strings.Cut(part, "=")
	if !ok || scan.IndexOptionKey(key) != scan.IndexOptLength {
		return 0, false, nil
	}
	n, err = indexLength(field, v)
	return n, true, err
}

// parseOrmIndexValue parses the value of an index or uniqueindex option of an orm
// tag, [<name>][:<priority>][:asc|:desc][:nullsfirst|:nullslast][:length=<n>][:includedeleted].
// A direction, a place of NULLs, a length or includedeleted alone is an error: it would name
// the index.
func parseOrmIndexValue(field string, o scan.Option) (indexDecl, error) {
	d := indexDecl{unique: o.Key == scan.OptUniqueIndex, priority: defaultIndexPriority}
	name, rest, more := strings.Cut(o.Value, ":")
	d.name = strings.TrimSpace(name)
	if _, sort := scan.ParseIndexSort(d.name); sort && !more {
		return indexDecl{}, fmt.Errorf("orm: field %s: %q would name the index %q; write %s::%s for the direction of the field's own index", field, o, d.name, o.Key, d.name)
	}
	if _, isLength, _ := ormIndexLength(field, d.name); isLength && !more {
		return indexDecl{}, fmt.Errorf("orm: field %s: %q would name the index %q; write %s::%s for the length of the field's own index", field, o, d.name, o.Key, d.name)
	}
	if (isIncludeDeleted(d.name) || nullsOption(d.name) != "") && !more {
		return indexDecl{}, fmt.Errorf("orm: field %s: %q would name the index %q; write %s::%s for the field's own index", field, o, d.name, o.Key, d.name)
	}
	if !more {
		return d, nil
	}
	parts := strings.Split(rest, ":")
	if isIncludeDeleted(parts[len(parts)-1]) {
		if d.includeDeleted = true; !d.unique {
			return indexDecl{}, errIncludeDeletedPlain(field)
		}
		if parts = parts[:len(parts)-1]; len(parts) == 0 {
			return d, nil
		}
	}
	n, isLength, err := ormIndexLength(field, parts[len(parts)-1])
	if err != nil {
		return indexDecl{}, err
	}
	if isLength {
		d.length = n
		if parts = parts[:len(parts)-1]; len(parts) == 0 {
			return d, nil
		}
	}
	if d.nulls = nullsOption(parts[len(parts)-1]); d.nulls != "" {
		if parts = parts[:len(parts)-1]; len(parts) == 0 {
			return d, nil
		}
	}
	prio, sort, hasSort := strings.Cut(strings.Join(parts, ":"), ":")
	if _, ok := scan.ParseIndexSort(prio); ok && !hasSort {
		sort, hasSort = prio, true
	} else {
		p, err := indexPriority(field, prio)
		if err != nil {
			return indexDecl{}, err
		}
		if d.name == "" {
			return indexDecl{}, fmt.Errorf("orm: field %s: an index priority needs an index name (index:<name>:<priority>)", field)
		}
		d.priority = p
	}
	if hasSort {
		var ok bool
		if d.desc, ok = scan.ParseIndexSort(sort); !ok {
			return indexDecl{}, fmt.Errorf("orm: field %s: index direction %q is not asc or desc", field, sort)
		}
	}
	return d, nil
}

// isIncludeDeleted reports whether part of an index value is the includedeleted
// option.
func isIncludeDeleted(part string) bool {
	return scan.IndexOptionKey(part) == scan.IndexOptIncludeDeleted
}

// nullsOption returns the option for the place of NULLs that part of an index value is, or "".
func nullsOption(part string) scan.IndexOptKey {
	switch k := scan.IndexOptionKey(part); k {
	case scan.IndexOptNullsFirst, scan.IndexOptNullsLast:
		return k
	}
	return ""
}

// errIncludeDeletedPlain is the error for includedeleted on a plain index of field.
func errIncludeDeletedPlain(field string) error {
	return fmt.Errorf("orm: field %s: includedeleted is an option of a unique index; a plain index holds the soft-deleted rows already", field)
}

// gormIndexDecls parses every `unique`, `index:` and `uniqueIndex:` entry of a
// gorm tag. An index value is "<name>[,<option>...]"; the honored options are
// priority:<n>, unique, class:UNIQUE, where:<predicate>, sort:asc, sort:desc,
// length:<n>, composite:<name>, which names an unnamed index after <name> so that several
// fields share it, and LiteORM's own nullsFirst, nullsLast and includeDeleted, which GORM
// ignores — any other option is an error. As in GORM, the index entries declare nothing when the last index and the last uniqueIndex entry are each empty (see
// scan.GormIndexed).
func gormIndexDecls(field, tag string) ([]indexDecl, error) {
	var out []indexDecl
	uniq := -1
	opts := scan.ParseOptions(scan.SplitGormTag(tag))
	indexed := scan.GormIndexed(opts)
	for _, o := range opts {
		switch o.Key {
		case scan.OptUnique:
			var err error
			if out, uniq, err = setUnique(field, scan.TagGorm, o, out, uniq); err != nil {
				return nil, err
			}
		case scan.OptIndex, scan.OptUniqueIndex:
			if !indexed {
				continue
			}
			d, err := parseGormIndexValue(field, o.Value)
			if err != nil {
				return nil, err
			}
			if d.unique = d.unique || o.Key == scan.OptUniqueIndex; d.includeDeleted && !d.unique {
				return nil, errIncludeDeletedPlain(field)
			}
			out = append(out, d)
		}
	}
	return out, nil
}

func parseGormIndexValue(field, v string) (indexDecl, error) {
	parts := splitEscaped(v, ',')
	d := indexDecl{name: strings.TrimSpace(parts[0]), priority: defaultIndexPriority}
	for _, opt := range parts[1:] {
		key, ov, hasValue := strings.Cut(strings.TrimSpace(opt), ":")
		ov = strings.TrimSpace(ov)
		switch scan.IndexOptionKey(key) {
		case "":
		case scan.IndexOptPriority:
			p, err := indexPriority(field, ov)
			if err != nil {
				return indexDecl{}, err
			}
			d.priority = p
		case scan.IndexOptUnique:
			// GORM makes the index unique for a bare unique or any value but an
			// empty one, unique:false included.
			d.unique = d.unique || !hasValue || ov != ""
		case scan.IndexOptClass:
			if !strings.EqualFold(ov, scan.IndexClassUnique) {
				return indexDecl{}, fmt.Errorf("orm: field %s: index class %q is not supported (only UNIQUE)", field, ov)
			}
			d.unique = true
		case scan.IndexOptWhere:
			if ov == "" {
				return indexDecl{}, fmt.Errorf("orm: field %s: index option where: needs a predicate", field)
			}
			d.where = ov
		case scan.IndexOptSort:
			var ok bool
			if d.desc, ok = scan.ParseIndexSort(ov); !ok {
				return indexDecl{}, fmt.Errorf("orm: field %s: index sort order %q is not asc or desc", field, ov)
			}
		case scan.IndexOptLength:
			n, err := indexLength(field, ov)
			if err != nil {
				return indexDecl{}, err
			}
			d.length = n
		case scan.IndexOptComposite:
			if ov == "" && d.name == "" {
				return indexDecl{}, fmt.Errorf("orm: field %s: index option composite: needs the name the fields of the index share", field)
			}
			d.composite = ov
		case scan.IndexOptIncludeDeleted:
			if hasValue {
				return indexDecl{}, fmt.Errorf("orm: field %s: index option includeDeleted takes no value (got %q)", field, ov)
			}
			d.includeDeleted = true
		case scan.IndexOptNullsFirst, scan.IndexOptNullsLast:
			if hasValue {
				return indexDecl{}, fmt.Errorf("orm: field %s: index option %s takes no value (got %q)", field, strings.TrimSpace(key), ov)
			}
			d.nulls = nullsOption(key)
		default:
			return indexDecl{}, fmt.Errorf("orm: field %s: index option %q is not supported (supported: priority, unique, class:UNIQUE, where, sort, length, composite, nullsFirst, nullsLast, includeDeleted)", field, strings.TrimSpace(opt))
		}
	}
	return d, nil
}

// splitEscaped splits s on sep, honoring a backslash-escaped separator.
func splitEscaped(s string, sep byte) []string {
	var out []string
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == sep:
			b.WriteByte(sep)
			i++
		case s[i] == sep:
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteByte(s[i])
		}
	}
	return append(out, b.String())
}

// setUnique applies a unique option of a tag of the given kind to the
// declarations out, where uniq is the position of the one a previous unique
// option added, or -1. unique is a flag, so a repeated one takes its last value:
// the earlier declaration is dropped and a set flag adds one at the end. In an
// orm tag any value but a boolean is an error, since a unique index is named
// with uniqueIndex; a gorm tag reads the value as GORM does (see
// scan.TagKind.Flag). It returns the new out and uniq.
func setUnique(field string, kind scan.TagKind, o scan.Option, out []indexDecl, uniq int) ([]indexDecl, int, error) {
	on := kind.Flag(o)
	if kind != scan.TagGorm {
		var err error
		if on, err = scan.ParseFlag(o.Value, o.HasValue); err != nil {
			return nil, -1, fmt.Errorf("orm: field %s: unique takes no value (got %q); name a unique index with uniqueIndex:<name>", field, o.Value)
		}
	}
	if uniq >= 0 {
		out = slices.Delete(out, uniq, uniq+1)
	}
	if !on {
		return out, -1, nil
	}
	return append(out, indexDecl{unique: true, priority: defaultIndexPriority}), len(out), nil
}

func indexPriority(field, v string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("orm: field %s: index priority %q is not an integer", field, v)
	}
	return p, nil
}

func indexLength(field, v string) (int, error) {
	n, ok := scan.ParseIndexLength(v)
	if !ok {
		return 0, fmt.Errorf("orm: field %s: index length %q is not a whole number", field, strings.TrimSpace(v))
	}
	return n, nil
}

// resolveIndexes groups the fields' index declarations into the model's index
// set. Fields sharing an explicit name form one composite index ordered by
// priority, ties in field order. A name used as both unique and non-unique, two
// different predicates on one name, or a field listed in one index twice with
// different priorities, directions, places of NULLs or lengths is an error — reported before any DDL runs; an identical
// repeated declaration is the same index.
func resolveIndexes(s *Schema) error {
	naming := scan.ActiveNaming()
	groups, err := groupIndexDecls(s, naming)
	if err != nil {
		return err
	}
	unique, plain := buildIndexes(s, groups)
	s.Indexes = append(unique, dropRedundantPlain(unique, plain)...)
	addSoftDeleteIndex(s, naming)
	markFieldIndexFlags(s)
	return nil
}

// indexGroup collects the fields' declarations of one index name.
type indexGroup struct {
	Index
	members  []indexMember
	declared string // first field naming the group, for error messages

	includeDeleted bool // a member has the includedeleted option
}

// indexMember is one column of an indexGroup: its priority, its place in field
// order for ties, its direction, where its tag places NULLs and its prefix length.
type indexMember struct {
	col      string
	priority int
	order    int
	desc     bool
	nulls    scan.IndexOptKey
	length   int
}

// groupIndexDecls groups the fields' index declarations by index name (case
// folded), in first-declaration order, checking that each group's declarations
// agree.
func groupIndexDecls(s *Schema, naming scan.Naming) ([]*indexGroup, error) {
	var groups []*indexGroup
	byName := map[string]*indexGroup{}
	order := 0
	for _, f := range s.Fields {
		if f.idxErr != nil {
			return nil, fmt.Errorf("%w (model %s)", f.idxErr, s.Table)
		}
		for _, d := range f.indexDecls {
			name, full := d.name, ""
			switch {
			case name != "":
			case d.composite != "":
				full = naming.IndexName(s.Table, d.composite, naming.Column(d.composite), d.unique)
			default:
				full = generatedName(s.Table, f, d.unique, naming)
			}
			if full != "" {
				name = scan.FitGormName(full, 0)
			}
			key := strings.ToLower(name)
			g := byName[key]
			if g == nil {
				g = &indexGroup{Index: Index{Name: name, Unique: d.unique, full: full}, declared: f.GoName}
				byName[key] = g
				groups = append(groups, g)
			}
			if g.Unique != d.unique {
				return nil, fmt.Errorf("orm: model %s: index %q is declared unique on one field and non-unique on another (%s, %s)", s.Table, name, g.declared, f.GoName)
			}
			g.includeDeleted = g.includeDeleted || d.includeDeleted
			if d.where != "" {
				if g.Where != "" && !samePredicate(g.Where, d.where, foldUnquoted) {
					return nil, fmt.Errorf("orm: model %s: index %q has conflicting where predicates %q and %q", s.Table, name, g.Where, d.where)
				}
				g.Where = d.where
			}
			if j := slices.IndexFunc(g.members, func(m indexMember) bool { return strings.EqualFold(m.col, f.Column) }); j >= 0 {
				if g.members[j].priority != d.priority {
					return nil, fmt.Errorf("orm: model %s: field %s is listed twice in index %q with different priorities", s.Table, f.GoName, name)
				}
				if g.members[j].desc != d.desc {
					return nil, fmt.Errorf("orm: model %s: field %s is listed twice in index %q with different directions", s.Table, f.GoName, name)
				}
				if g.members[j].nulls != d.nulls {
					return nil, fmt.Errorf("orm: model %s: field %s is listed twice in index %q with different places of NULLs", s.Table, f.GoName, name)
				}
				if g.members[j].length != d.length {
					return nil, fmt.Errorf("orm: model %s: field %s is listed twice in index %q with different lengths", s.Table, f.GoName, name)
				}
				continue // a repeated identical declaration (e.g. gorm unique;uniqueIndex)
			}
			g.members = append(g.members, indexMember{col: f.Column, priority: d.priority, order: order, desc: d.desc, nulls: d.nulls, length: d.length})
			order++
		}
	}
	return groups, nil
}

// generatedName names the unnamed index of f on table, in full. A plain index beside an
// unnamed unique one on the same field takes its native name where naming gives
// both one name (GormNaming's idx_<table>_<column>), since the two are separate
// indexes.
func generatedName(table string, f *Field, unique bool, naming scan.Naming) string {
	name := naming.IndexName(table, f.GoName, f.Column, unique)
	if !unique && name == naming.IndexName(table, f.GoName, f.Column, true) &&
		slices.ContainsFunc(f.indexDecls, func(d indexDecl) bool { return d.name == "" && d.unique }) {
		return scan.NativeNaming.IndexName(table, f.GoName, f.Column, false)
	}
	return name
}

// buildIndexes orders each group's columns by priority, ties in field order,
// and splits the indexes into unique and plain ones, each in group order. A
// unique index of a soft-delete model constrains only the live rows, unless it has the
// includedeleted option.
func buildIndexes(s *Schema, groups []*indexGroup) (unique, plain []Index) {
	for _, g := range groups {
		slices.SortStableFunc(g.members, func(a, b indexMember) int {
			return cmp.Or(cmp.Compare(a.priority, b.priority), cmp.Compare(a.order, b.order))
		})
		for _, m := range g.members {
			g.Columns = append(g.Columns, m.col)
		}
		if slices.ContainsFunc(g.members, func(m indexMember) bool { return m.desc }) {
			for _, m := range g.members {
				g.Desc = append(g.Desc, m.desc)
			}
		}
		if slices.ContainsFunc(g.members, func(m indexMember) bool { return m.nulls != "" }) {
			for _, m := range g.members {
				g.nulls = append(g.nulls, m.nulls)
			}
		}
		if slices.ContainsFunc(g.members, func(m indexMember) bool { return m.length > 0 }) {
			for _, m := range g.members {
				g.PrefixLengths = append(g.PrefixLengths, m.length)
			}
		}
		g.LiveRowsOnly = g.Unique && s.SoftDelete != nil && !g.includeDeleted
		if g.Unique {
			unique = append(unique, g.Index)
		} else {
			plain = append(plain, g.Index)
		}
	}
	return unique, plain
}

// dropRedundantPlain removes from plain each single-column index on a column
// that already carries a single-column unique index over every row. A unique
// index that constrains only some rows — one with a predicate, or one scoped to
// live rows under soft delete — can't serve lookups over all rows, one with a
// prefix length holds only a part of the value, and one that a tag gives another place for
// NULLs serves another order, so the plain index is kept beside it.
func dropRedundantPlain(unique, plain []Index) []Index {
	return slices.DeleteFunc(plain, func(ix Index) bool {
		return len(ix.Columns) == 1 && slices.ContainsFunc(unique, func(u Index) bool {
			return len(u.Columns) == 1 && strings.EqualFold(u.Columns[0], ix.Columns[0]) && u.Where == "" && !u.LiveRowsOnly && u.PrefixLengths == nil && slices.Equal(u.nulls, ix.nulls)
		})
	})
}

// addSoftDeleteIndex appends the plain index soft delete implies on its column,
// since every default read filters on it — unless the model already declares
// one.
func addSoftDeleteIndex(s *Schema, naming scan.Naming) {
	sd := s.SoftDelete
	if sd == nil || slices.ContainsFunc(s.Indexes, func(ix Index) bool {
		return !ix.Unique && ix.Where == "" && len(ix.Columns) == 1 && strings.EqualFold(ix.Columns[0], sd.Column)
	}) {
		return
	}
	full := generatedName(s.Table, sd, false, naming)
	s.Indexes = append(s.Indexes, Index{Name: scan.FitGormName(full, 0), Columns: []string{sd.Column}, Implied: true, full: full})
}

// markFieldIndexFlags sets each field's Unique (it alone carries a unique
// index) and HasIndex/IndexName (the first declared plain index it is part
// of) from s.Indexes.
func markFieldIndexFlags(s *Schema) {
	for _, f := range s.Fields {
		for _, ix := range s.Indexes {
			if ix.Implied || !slices.ContainsFunc(ix.Columns, func(c string) bool { return strings.EqualFold(c, f.Column) }) {
				continue
			}
			if ix.Unique && len(ix.Columns) == 1 {
				f.Unique = true
			}
			if !ix.Unique && !f.HasIndex {
				f.HasIndex, f.IndexName = true, ix.Name
			}
		}
	}
}

// indexSpec is an index rendered for one dialect: its predicate is the full SQL
// WHERE text (an explicit predicate, the soft-delete scope and the NULL-key
// exemption combined, see modelIndexSpecs). Both
// model-declared and live indexes are compared and rendered in this form.
type indexSpec struct {
	Name       string
	Table      string
	Columns    []string
	Nulls      []nullOrder // where each key column keeps NULLs; nil for unknown
	Desc       []bool      // the key columns kept in descending order; nil for none
	Prefix     []int       // the prefix length of each key column, 0 for all of it; nil for none
	Unique     bool
	Where      string
	Constraint bool // live only: backed by a table-level UNIQUE constraint
	Opaque     bool // live only: has an expression key part that cannot be rebuilt
	OtherKind  bool // live only: of another kind than CREATE INDEX builds
	indexProperties
}

// indexProperties are what a live index has and no model index declares, the first
// three as SQL of the statement that creates it, to restore the index after it was
// replaced. Only rules counts when a live index is compared with a model's.
type indexProperties struct {
	opts []string // per key column, what follows it: a collation, an operator class
	kind string   // what follows CREATE [UNIQUE], or UNIQUE in a constraint: CLUSTERED
	tail string   // what follows the key: INCLUDE (…)
	lost string   // the properties the catalog query can't render, by name

	// rules are the properties that make a unique index refuse other rows than a
	// plain one on the same key, by name: NULLS NOT DISTINCT.
	rules []string
}

// nullOrder is where an index key column keeps NULLs. It is known only on a
// dialect that sorts NULL high and can place it (dialect.FeatNullsSortHigh and
// dialect.FeatNullsOrder), and there only for an index that keeps an order.
type nullOrder uint8

const (
	nullsUnknown nullOrder = iota
	nullsLow               // below every value: NULLS FIRST ascending, NULLS LAST descending
	nullsHigh              // above every value, the dialect's own order
)

// nullOrders returns where ix keeps NULLs on d, or nil where d gives no choice; a tag that
// places them is an error there. A column without such a tag that can hold a NULL keeps it low, as a typed ORDER BY
// term asks for (see query.OrderTerm), so the index serves the term in both
// directions; any other column keeps the dialect's order, since a term on it
// names none. Both ask scan.HoldsNullOf, so they agree.
func nullOrders(s *Schema, ix Index, d dialect.Dialect) ([]nullOrder, error) {
	if !d.Features().Has(dialect.FeatNullsSortHigh | dialect.FeatNullsOrder) {
		if ix.nulls != nil {
			return nil, unsupported.Mark(fmt.Errorf("orm: index %q on %q has the option nullsfirst or nullslast, but an index of %s has one place for NULLs, below every value", ix.nameOn(d), s.Table, d.Name()))
		}
		return nil, nil
	}
	out := make([]nullOrder, len(ix.Columns))
	for i, c := range ix.Columns {
		low := scan.HoldsNullOf(s.Type, c)
		if ix.nulls != nil && ix.nulls[i] != "" {
			low = (ix.nulls[i] == scan.IndexOptNullsLast) == (ix.Desc != nil && ix.Desc[i])
		}
		out[i] = nullsHigh
		if low {
			out[i] = nullsLow
		}
	}
	return out, nil
}

// sameDirection reports whether two indexes on the same columns keep each in the
// same direction. A column without one is ascending.
func sameDirection(a, b []bool) bool {
	for i := range max(len(a), len(b)) {
		if (i < len(a) && a[i]) != (i < len(b) && b[i]) {
			return false
		}
	}
	return true
}

// sameNullOrder reports whether two indexes on the same columns keep NULLs
// alike. An unknown order equals any.
func sameNullOrder(a, b []nullOrder) bool {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] && a[i] != nullsUnknown && b[i] != nullsUnknown {
			return false
		}
	}
	return true
}

// liveRowsScoped reports whether d can scope a unique index to rows that are not
// soft-deleted: with a partial index (dialect.FeatPartialIndex) or a functional
// one (dialect.FeatFunctionalIndex). A server with neither (MariaDB, MySQL
// before 8.0.13) cannot, so a soft-delete model's unique index there is a plain
// unique index over all rows.
func liveRowsScoped(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatPartialIndex) || d.Features().Has(dialect.FeatFunctionalIndex)
}

// modelIndexSpecs renders the model's indexes for d. A unique index admits any
// number of rows with a NULL in the key on every dialect: where the server
// counts NULLs as equal (dialect.FeatUniqueNullsNotDistinct), the index of a key
// with nullable columns covers only the rows where each of them IS NOT NULL. A
// prefix length is dropped on a dialect whose indexes have none (see
// dialect.SchemaRules.IndexPrefixLength).
func modelIndexSpecs(s *Schema, d dialect.Dialect) ([]indexSpec, error) {
	out := make([]indexSpec, 0, len(s.Indexes))
	for _, ix := range s.Indexes {
		// A comment at the end of the predicate would take in what follows it.
		ix.Where = sqlgen.StripComments(ix.Where, d.Features())
		where := ix.Where
		and := func(cond string) {
			if where == "" {
				where = cond
			} else {
				where += " AND " + cond
			}
		}
		if ix.Unique && where != "" {
			where = "(" + where + ")"
		}
		if ix.LiveRowsOnly && liveRowsScoped(d) {
			and(string(d.QuoteIdent(nil, s.SoftDelete.Column)) + " IS NULL")
		}
		if ix.Unique && d.Features().Has(dialect.FeatUniqueNullsNotDistinct|dialect.FeatPartialIndex) {
			for _, col := range nullableColumns(s, ix.Columns) {
				if cond := string(d.QuoteIdent(nil, col)) + " IS NOT NULL"; !hasConjunct(ix.Where, cond, syntaxOf(d)) {
					and(cond)
				}
			}
		}
		if ix.Unique && where == "("+ix.Where+")" {
			where = ix.Where // nothing was added
		}
		nulls, err := nullOrders(s, ix, d)
		if err != nil {
			return nil, err
		}
		spec := indexSpec{Name: ix.nameOn(d), Table: s.Table, Columns: ix.Columns, Nulls: nulls, Desc: ix.Desc, Unique: ix.Unique, Where: where}
		if sqlgen.SchemaRules(d).IndexPrefixLength {
			spec.Prefix = ix.PrefixLengths
		}
		out = append(out, spec)
	}
	return out, nil
}

// nameOn returns the name ix is built under on d; one given in a tag is used as it is.
func (ix Index) nameOn(d dialect.Dialect) string {
	if ix.full == "" {
		return ix.Name
	}
	return generatedNameOn(ix.full, d)
}

// generatedNameOn returns the name that an index or a constraint whose generated name is
// full gets on d: the one GORM gives it there. Where the database counts bytes, a name
// that GORM leaves too long, because it counts characters, is shortened further, so that
// two long names stay two.
func generatedNameOn(full string, d dialect.Dialect) string {
	l, ok := d.(dialect.IdentifierLimiter)
	if !ok {
		return scan.FitGormName(full, 0)
	}
	limit := l.MaxIdentifierBytes()
	return scan.FitIdentifier(scan.FitGormName(full, limit), limit)
}

// nullableColumns returns those of cols whose column s does not make NOT NULL,
// as it does each column of the primary key.
func nullableColumns(s *Schema, cols []string) []string {
	var out []string
	for _, c := range cols {
		if slices.ContainsFunc(s.Fields, func(f *Field) bool {
			return strings.EqualFold(f.Column, c) && !f.NotNull
		}) {
			out = append(out, c)
		}
	}
	return out
}

// hasConjunct reports whether cond is one of the conditions where joins with
// AND.
func hasConjunct(where, cond string, syn sqlSyntax) bool {
	if where == "" {
		return false
	}
	want := canonicalSQL(cond, syn)
	return slices.ContainsFunc(splitTop(stripWrap(tokenizeSQL(where, syn)), "and"), func(t []sqlTok) bool {
		return canonExpr(rewriteTokens(t)) == want
	})
}

// nullScope matches a canonical "<column> IS NULL" predicate — the soft-delete
// scope, which MySQL renders as a functional index.
var nullScope = regexp.MustCompile("^" + canonicalIdent + " is null$")

// createIndexSQL renders the CREATE statement for spec; see indexKeySQL for
// what a dialect can't build.
func createIndexSQL(d dialect.Dialect, spec indexSpec) (string, error) {
	key, err := indexKeySQL(d, spec)
	if err != nil {
		return "", err
	}
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	return "CREATE " + indexKeyword(spec) + " " + q(spec.Name) + " ON " + q(spec.Table) + " " + key, nil
}

func indexKeyword(spec indexSpec) string {
	words := make([]string, 0, 3)
	if spec.Unique {
		words = append(words, "UNIQUE")
	}
	if spec.kind != "" {
		words = append(words, spec.kind)
	}
	return strings.Join(append(words, "INDEX"), " ")
}

// keyColumn renders spec's key column i with what follows its name, up to its
// order.
func (spec indexSpec) keyColumn(d dialect.Dialect, i int) string {
	s := string(d.QuoteIdent(nil, spec.Columns[i]))
	if n := spec.prefix(i); n > 0 {
		s += " (" + strconv.Itoa(n) + ")"
	}
	if i < len(spec.opts) && spec.opts[i] != "" {
		s += " " + spec.opts[i]
	}
	return s
}

// prefix returns the prefix length of spec's key column i, 0 for the whole column.
func (spec indexSpec) prefix(i int) int {
	if i < len(spec.Prefix) {
		return spec.Prefix[i]
	}
	return 0
}

// wholeColumns reports whether spec's first n key columns are indexed whole.
func (spec indexSpec) wholeColumns(n int) bool {
	for i := range n {
		if spec.prefix(i) > 0 {
			return false
		}
	}
	return true
}

// samePrefix reports whether the live index holds as much of each key column as
// the model's. A non-unique model index that declares no length takes any: the
// prefix changes no rule, and somebody chose it for the size.
func samePrefix(live, model indexSpec) bool {
	n := len(model.Columns)
	if !model.Unique && model.wholeColumns(n) {
		return true
	}
	for i := range n {
		if live.prefix(i) != model.prefix(i) {
			return false
		}
	}
	return true
}

// prefixRules names the prefix lengths of spec for a message, one entry per column
// that has one.
func (spec indexSpec) prefixRules() []string {
	var out []string
	for i, c := range spec.Columns {
		if n := spec.prefix(i); n > 0 {
			out = append(out, fmt.Sprintf("prefix length %s(%d)", c, n))
		}
	}
	return out
}

// tailSQL renders what stands between spec's key and its predicate.
func (spec indexSpec) tailSQL() string {
	if spec.tail == "" {
		return ""
	}
	return " " + spec.tail
}

// keyOrder renders the order of spec's key column i as it follows the column: the
// direction, and the placement of NULLs where the column keeps them low. An
// ascending column in the dialect's own order needs neither.
func (spec indexSpec) keyOrder(i int) string {
	desc := i < len(spec.Desc) && spec.Desc[i]
	low := i < len(spec.Nulls) && spec.Nulls[i] == nullsLow
	switch {
	case desc && low:
		return " DESC NULLS LAST"
	case desc:
		return " DESC"
	case low:
		return " NULLS FIRST"
	}
	return ""
}

// indexKeySQL renders the parenthesized key of spec, what follows it and its WHERE
// clause. On a
// dialect without partial indexes (dialect.FeatPartialIndex) but with functional
// ones, a "<column> IS NULL" scope becomes functional key parts that yield NULL
// (and so drop out of uniqueness) for rows outside the scope; any other
// predicate, or any predicate on a dialect with neither, is an error.
func indexKeySQL(d dialect.Dialect, spec indexSpec) (string, error) {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	parts := make([]string, len(spec.Columns))
	for i := range spec.Columns {
		parts[i] = spec.keyColumn(d, i)
	}
	where := ""
	switch {
	case spec.Where == "":
	case d.Features().Has(dialect.FeatPartialIndex):
		where = " WHERE " + spec.Where
	case !d.Features().Has(dialect.FeatFunctionalIndex):
		return "", unsupported.Mark(fmt.Errorf("orm: index %q on %q has predicate %q, but this %s server has neither partial nor functional indexes", spec.Name, spec.Table, spec.Where, d.Name()))
	default:
		m := nullScope.FindStringSubmatch(canonicalSQL(spec.Where, syntaxOf(d)))
		if m == nil {
			return "", unsupported.Mark(fmt.Errorf("orm: index %q on %q has predicate %q, but %s has no partial indexes", spec.Name, spec.Table, spec.Where, d.Name()))
		}
		for i, p := range parts {
			if n := spec.prefix(i); n > 0 { // an expression takes no prefix length
				p = "LEFT(" + q(spec.Columns[i]) + ", " + strconv.Itoa(n) + ")"
			}
			parts[i] = "(CASE WHEN " + q(identName(m[1])) + " IS NULL THEN " + p + " ELSE NULL END)"
		}
	}
	for i := range parts {
		parts[i] += spec.keyOrder(i)
	}
	return "(" + strings.Join(parts, ", ") + ")" + spec.tailSQL() + where, nil
}

// droppable reports whether d can drop the live index in place: any but one
// backing a UNIQUE table constraint where a table's constraints can't be changed
// (SQLite, see dialect.SchemaRules.AlterUniqueConstraint).
func droppable(d dialect.Dialect, live indexSpec) bool {
	return !live.Constraint || sqlgen.SchemaRules(d).AlterUniqueConstraint
}

// replaceIndexSQL renders the statements that replace the live index with the
// model's. ok is false when d can't drop the live index in place (a UNIQUE
// table constraint on SQLite). On a dialect with transactional DDL the
// statements are all-or-nothing only inside a transaction; with
// dialect.SchemaRules.AlterTableIndexes they are one atomic statement.
func replaceIndexSQL(d dialect.Dialect, live, model indexSpec) (stmts []string, ok bool, err error) {
	if !droppable(d, live) {
		return nil, false, nil
	}
	if sqlgen.SchemaRules(d).AlterTableIndexes {
		key, err := indexKeySQL(d, model)
		if err != nil {
			return nil, false, err
		}
		q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
		return []string{"ALTER TABLE " + q(model.Table) + " DROP INDEX " + q(live.Name) + ", ADD " + indexKeyword(model) + " " + q(model.Name) + " " + key}, true, nil
	}
	create, err := createIndexSQL(d, model)
	if err != nil {
		return nil, false, err
	}
	return []string{strings.TrimSuffix(dropIndexSQL(d, live), ";"), create}, true, nil
}

// dropIndexSQL renders the statement removing a live index. An index backing a
// UNIQUE table constraint is dropped through its constraint
// (dialect.SchemaRules.AlterUniqueConstraint); a dialect that cannot drop such a
// constraint in place (SQLite) gets a commented rebuild note instead.
func dropIndexSQL(d dialect.Dialect, spec indexSpec) string {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	if spec.Constraint {
		if !droppable(d, spec) {
			return commentLine("the UNIQUE table constraint behind " + spec.Name + " cannot be dropped in place — rebuild " + spec.Table + " without it")
		}
		return "ALTER TABLE " + q(spec.Table) + " DROP CONSTRAINT " + q(spec.Name) + ";"
	}
	if sqlgen.SchemaRules(d).DropIndexOnTable {
		return "DROP INDEX " + q(spec.Name) + " ON " + q(spec.Table) + ";"
	}
	return "DROP INDEX " + q(spec.Name) + ";"
}

// unrestorable says why no statement can restore the live index spec as it is, or
// returns "".
func unrestorable(d dialect.Dialect, spec indexSpec) string {
	switch {
	case spec.lost != "":
		return "it has a property that can't be restored: " + spec.lost
	case spec.Constraint: // has no predicate
		return ""
	case !oneExpression(d, spec.Where):
		return "its predicate, as read from the catalog, is not one plain expression: " + spec.Where
	}
	if _, err := createIndexSQL(d, spec); err != nil {
		return err.Error()
	}
	return ""
}

// recreateIndexSQL renders the statement restoring a live index (the down side
// of a migration that replaces it) as the catalog describes it: its columns with
// the order of each, its uniqueness, its predicate and its other properties. For
// one it can't restore in full it is a comment saying why.
func recreateIndexSQL(d dialect.Dialect, spec indexSpec) string {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	if spec.Opaque {
		return commentLine("restore expression index " + spec.Name + " on " + spec.Table + " manually")
	}
	if spec.Constraint {
		if !droppable(d, spec) {
			return commentLine("restore the UNIQUE table constraint behind " + spec.Name + " by rebuilding " + spec.Table)
		}
	}
	if why := unrestorable(d, spec); why != "" {
		return commentLine("restore index " + spec.Name + " on " + spec.Table + " manually: " + why)
	}
	if spec.Constraint {
		cols := make([]string, len(spec.Columns))
		for i := range spec.Columns {
			cols[i] = spec.keyColumn(d, i) + spec.keyOrder(i)
		}
		unique := "UNIQUE "
		if spec.kind != "" {
			unique += spec.kind + " "
		}
		return "ALTER TABLE " + q(spec.Table) + " ADD CONSTRAINT " + q(spec.Name) + " " + unique + "(" + strings.Join(cols, ", ") + ")" + spec.tailSQL() + ";"
	}
	stmt, err := createIndexSQL(d, spec)
	if err != nil { // unrestorable has said so
		return commentLine(err.Error())
	}
	return stmt + ";"
}

// keptBecause says why the live index stays whatever the caller asks for, or
// returns "": a UNIQUE table constraint can't be dropped in place on every dialect,
// and a unique index with rules of its own, or with a prefix length where the model
// declares none, refuses other rows than the model's unique index, so replacing it
// would silently change which rows the table takes.
func keptBecause(d dialect.Dialect, live, model indexSpec) string {
	switch {
	case !droppable(d, live):
		return "a UNIQUE table constraint cannot be dropped in place"
	case model.Unique:
		rules := live.rules
		if model.wholeColumns(len(model.Columns)) {
			rules = slices.Concat(live.prefixRules(), rules)
		}
		if len(rules) > 0 {
			return "it refuses other rows than the model's unique index: " + strings.Join(rules, " and ")
		}
	}
	return ""
}

// sameColumns reports whether two indexes key the same columns in the same order.
func sameColumns(a, b []string) bool {
	return slices.EqualFunc(a, b, strings.EqualFold)
}

// samePredicate reports whether two predicates are equivalent: equal once both
// are in canonicalSQL form under syn. An empty predicate (a full index) equals
// only another empty one.
func samePredicate(a, b string, syn sqlSyntax) bool {
	return canonicalSQL(a, syn) == canonicalSQL(b, syn)
}

// indexDifference says how the live index differs from the model's: its key
// columns, uniqueness (with the rules a model's index never has), prefix lengths,
// predicate, direction and order of NULLs, those that differ, with both values.
func indexDifference(live, model indexSpec, syn sqlSyntax) string {
	var parts []string
	add := func(what, l, m string) { parts = append(parts, what+": live "+l+", model "+m) }
	if !sameColumns(live.Columns, model.Columns) {
		add("columns", "("+strings.Join(live.Columns, ", ")+")", "("+strings.Join(model.Columns, ", ")+")")
	}
	if live.Unique != model.Unique {
		unique := map[bool]string{true: "unique", false: "not unique"}
		add("uniqueness", unique[live.Unique], unique[model.Unique])
	} else if len(live.rules) > 0 {
		add("uniqueness", "with "+strings.Join(live.rules, " and "), "without")
	}
	if sameColumns(live.Columns, model.Columns) && !samePrefix(live, model) {
		add("key", cmp.Or(strings.Join(live.prefixRules(), " and "), "whole columns"), cmp.Or(strings.Join(model.prefixRules(), " and "), "whole columns"))
	}
	if !samePredicate(live.Where, model.Where, syn) {
		add("predicate", cmp.Or(live.Where, "none"), cmp.Or(model.Where, "none"))
	}
	if live.OtherKind {
		add("kind", "another than CREATE INDEX builds ("+cmp.Or(live.lost, "unnamed")+")", "what CREATE INDEX builds")
	}
	if sameColumns(live.Columns, model.Columns) && !live.OtherKind {
		var order []string
		if !sameDirection(live.Desc, model.Desc) {
			order = append(order, "direction")
		}
		if !sameNullOrder(live.Nulls, model.Nulls) {
			order = append(order, "NULL order")
		}
		if len(order) > 0 {
			add(strings.Join(order, " and "), live.nullPlacement(), model.nullPlacement())
		}
	}
	return strings.Join(parts, "; ")
}

// nullPlacement describes the order of spec's key columns with the place of NULLs
// in each, for a difference.
func (spec indexSpec) nullPlacement() string {
	parts := slices.Clone(spec.Columns)
	for i := range parts {
		parts[i] += spec.keyOrder(i)
		if i >= len(spec.Nulls) || spec.Nulls[i] != nullsHigh {
			continue
		}
		// keyOrder leaves out the dialect's own placement.
		if i < len(spec.Desc) && spec.Desc[i] {
			parts[i] += " NULLS FIRST"
		} else {
			parts[i] += " NULLS LAST"
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}
