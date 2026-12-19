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
)

// Index is one secondary index a model declares, resolved from its field tags
// when the schema is built. Fields that name the same index form one composite
// index; an unnamed index covers its single field.
type Index struct {
	// Name is the index name: the explicit tag name, else ux_<table>_<column>
	// (unique) or ix_<table>_<column> (non-unique) — GORM's idx_<table>_<column>
	// under GormNaming.
	Name string
	// Columns are the indexed columns in key order: ascending priority, ties in
	// field declaration order.
	Columns []string
	Unique  bool
	// Where is an explicit partial-index predicate (raw SQL from a gorm
	// `where:` index option), empty for none.
	Where string
	// LiveRowsOnly marks a unique index on a soft-delete model: it constrains
	// only rows that are not soft-deleted (a partial index, or a functional index
	// on MySQL), so a soft-deleted row releases its unique value.
	LiveRowsOnly bool
	// Implied marks the index soft delete adds on the soft-delete column (every
	// default read filters on it); it is not declared by a tag.
	Implied bool
}

// defaultIndexPriority is the key position of a field that gives no priority,
// so explicit priorities below it sort first and ties keep field order.
const defaultIndexPriority = 10

// indexDecl is one index membership a field's tag declares.
type indexDecl struct {
	name     string // explicit name; empty for the field's own single-column index
	unique   bool
	priority int
	where    string
}

// fieldIndexDecls reads a field's index declarations from its raw tag — the orm
// tag when present, else the gorm tag — so a gorm tag may list several index
// entries on one field. Unsupported options are an error, never folded into the
// index name.
func fieldIndexDecls(sf reflect.StructField) ([]indexDecl, error) {
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		return ormIndexDecls(sf.Name, tag)
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		return gormIndexDecls(sf.Name, tag)
	}
	return nil, nil
}

// ormIndexDecls parses the orm-tag index options:
//
//	unique                         single-column unique index
//	index                          single-column index
//	index:<name>[:<priority>]      member of the named (composite) index
//	uniqueindex[:<name>[:<priority>]]
//
// The orm tag is comma-separated, so a key position is attached to the index
// name with a colon (index:idx_cv_file:2) rather than given as its own option; a
// standalone index sub-option (priority:, where:, …) is an error, since it
// can't say which index it belongs to.
func ormIndexDecls(field, tag string) ([]indexDecl, error) {
	_, opts := scan.ParseList(tag)
	var out []indexDecl
	for _, o := range opts {
		k, v, hasV := strings.Cut(strings.TrimSpace(o), ":")
		v = strings.TrimSpace(v)
		switch key := scan.OptionKey(k); key {
		case scan.OptUnique:
			on, err := uniqueFlag(field, v, hasV)
			if err != nil {
				return nil, err
			}
			if on {
				out = append(out, indexDecl{unique: true, priority: defaultIndexPriority})
			}
		case scan.OptIndex, scan.OptUniqueIndex:
			d := indexDecl{unique: key == scan.OptUniqueIndex, priority: defaultIndexPriority}
			name, prio, hasPrio := strings.Cut(v, ":")
			d.name = strings.TrimSpace(name)
			if hasPrio {
				p, err := indexPriority(field, prio)
				if err != nil {
					return nil, err
				}
				if d.name == "" {
					return nil, fmt.Errorf("orm: field %s: an index priority needs an index name (index:<name>:<priority>)", field)
				}
				d.priority = p
			}
			out = append(out, d)
		case "priority", "where", "class", "sort", "length", "expression", "composite", "option", "collate":
			return nil, fmt.Errorf("orm: field %s: %q is an index sub-option, which the comma-separated orm tag can't attach to an index — give a key position as index:<name>:<priority> (or uniqueindex:<name>:<priority>), and use the gorm tag for other index options", field, strings.TrimSpace(o))
		}
	}
	return out, nil
}

// gormIndexDecls parses every `unique`, `index:` and `uniqueIndex:` entry of a
// gorm tag. An index value is "<name>[,<option>...]"; the honoured options are
// priority:<n>, unique, class:UNIQUE, where:<predicate> and sort:asc — any
// other option is an error.
func gormIndexDecls(field, tag string) ([]indexDecl, error) {
	var out []indexDecl
	for part := range strings.SplitSeq(tag, ";") {
		k, v, hasV := strings.Cut(strings.TrimSpace(part), ":")
		v = strings.TrimSpace(v)
		switch key := scan.OptionKey(k); key {
		case scan.OptUnique:
			on, err := uniqueFlag(field, v, hasV)
			if err != nil {
				return nil, err
			}
			if on {
				out = append(out, indexDecl{unique: true, priority: defaultIndexPriority})
			}
		case scan.OptIndex, scan.OptUniqueIndex:
			d, err := parseGormIndexValue(field, v)
			if err != nil {
				return nil, err
			}
			d.unique = d.unique || key == scan.OptUniqueIndex
			out = append(out, d)
		}
	}
	return out, nil
}

func parseGormIndexValue(field, v string) (indexDecl, error) {
	parts := splitEscaped(v, ',')
	d := indexDecl{name: strings.TrimSpace(parts[0]), priority: defaultIndexPriority}
	for _, opt := range parts[1:] {
		ok, ov, _ := strings.Cut(strings.TrimSpace(opt), ":")
		ov = strings.TrimSpace(ov)
		switch strings.ToLower(strings.TrimSpace(ok)) {
		case "":
		case "priority":
			p, err := indexPriority(field, ov)
			if err != nil {
				return indexDecl{}, err
			}
			d.priority = p
		case "unique":
			d.unique = true
		case "class":
			if !strings.EqualFold(ov, "unique") {
				return indexDecl{}, fmt.Errorf("orm: field %s: index class %q is not supported (only UNIQUE)", field, ov)
			}
			d.unique = true
		case "where":
			if ov == "" {
				return indexDecl{}, fmt.Errorf("orm: field %s: index option where: needs a predicate", field)
			}
			d.where = ov
		case "sort":
			if !strings.EqualFold(ov, "asc") {
				return indexDecl{}, fmt.Errorf("orm: field %s: index sort order %q is not supported (indexes are ascending)", field, ov)
			}
		default:
			return indexDecl{}, fmt.Errorf("orm: field %s: index option %q is not supported (supported: priority, unique, class:UNIQUE, where, sort:asc)", field, strings.TrimSpace(opt))
		}
	}
	return d, nil
}

// splitEscaped splits s on sep, honouring a backslash-escaped separator.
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

func uniqueFlag(field, v string, hasV bool) (bool, error) {
	if !hasV || v == "" || strings.EqualFold(v, "true") {
		return true, nil
	}
	if strings.EqualFold(v, "false") {
		return false, nil
	}
	return false, fmt.Errorf("orm: field %s: unique takes no value (got %q); name a unique index with uniqueIndex:<name>", field, v)
}

func indexPriority(field, v string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("orm: field %s: index priority %q is not an integer", field, v)
	}
	return p, nil
}

// resolveIndexes groups the fields' index declarations into the model's index
// set. Fields sharing an explicit name form one composite index ordered by
// priority, ties in field order. A name used as both unique and non-unique, two
// different predicates on one name, or a field listed in one index twice with
// different priorities is an error — reported before any DDL runs; an identical
// repeated declaration is the same index.
func resolveIndexes(s *Schema) error {
	type member struct {
		col      string
		priority int
		order    int
	}
	type group struct {
		Index
		key      string
		members  []member
		declared string // first field naming the group, for error messages
	}
	naming := scan.ActiveNaming()
	var groups []*group
	byName := map[string]*group{}
	order := 0
	for _, f := range s.Fields {
		if f.idxErr != nil {
			return fmt.Errorf("%w (model %s)", f.idxErr, s.Table)
		}
		for _, d := range f.indexDecls {
			name := d.name
			if name == "" {
				name = naming.IndexName(s.Table, f.GoName, f.Column, d.unique)
			}
			key := strings.ToLower(name)
			g := byName[key]
			if g == nil {
				g = &group{Index: Index{Name: name, Unique: d.unique}, key: key, declared: f.GoName}
				byName[key] = g
				groups = append(groups, g)
			}
			if g.Unique != d.unique {
				return fmt.Errorf("orm: model %s: index %q is declared unique on one field and non-unique on another (%s, %s)", s.Table, name, g.declared, f.GoName)
			}
			if d.where != "" {
				if g.Where != "" && !samePredicate(g.Where, d.where) {
					return fmt.Errorf("orm: model %s: index %q has conflicting where predicates %q and %q", s.Table, name, g.Where, d.where)
				}
				g.Where = d.where
			}
			if j := slices.IndexFunc(g.members, func(m member) bool { return strings.EqualFold(m.col, f.Column) }); j >= 0 {
				if g.members[j].priority != d.priority {
					return fmt.Errorf("orm: model %s: field %s is listed twice in index %q with different priorities", s.Table, f.GoName, name)
				}
				continue // a repeated identical declaration (e.g. gorm unique;uniqueIndex)
			}
			g.members = append(g.members, member{col: f.Column, priority: d.priority, order: order})
			order++
		}
	}
	var unique, plain []Index
	for _, g := range groups {
		slices.SortStableFunc(g.members, func(a, b member) int {
			return cmp.Or(cmp.Compare(a.priority, b.priority), cmp.Compare(a.order, b.order))
		})
		for _, m := range g.members {
			g.Columns = append(g.Columns, m.col)
		}
		g.LiveRowsOnly = g.Unique && s.SoftDelete != nil
		if g.Unique {
			unique = append(unique, g.Index)
		} else {
			plain = append(plain, g.Index)
		}
	}
	// A single-column index on a column that already carries a single-column
	// unique index over every row is redundant and is not emitted. A unique
	// index that constrains only some rows — one with a predicate, or one scoped
	// to live rows under soft delete — can't serve lookups over all rows, so the
	// plain index is kept beside it.
	soleUnique := map[string]bool{}
	for _, ix := range unique {
		if len(ix.Columns) == 1 && ix.Where == "" && !ix.LiveRowsOnly {
			soleUnique[strings.ToLower(ix.Columns[0])] = true
		}
	}
	plain = slices.DeleteFunc(plain, func(ix Index) bool {
		return len(ix.Columns) == 1 && soleUnique[strings.ToLower(ix.Columns[0])]
	})
	s.Indexes = append(unique, plain...)
	// Soft delete implies a plain index on its column, since every default read
	// filters on it — unless the model already declares one.
	if sd := s.SoftDelete; sd != nil && !slices.ContainsFunc(s.Indexes, func(ix Index) bool {
		return !ix.Unique && ix.Where == "" && len(ix.Columns) == 1 && strings.EqualFold(ix.Columns[0], sd.Column)
	}) {
		s.Indexes = append(s.Indexes, Index{Name: naming.IndexName(s.Table, sd.GoName, sd.Column, false), Columns: []string{sd.Column}, Implied: true})
	}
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
	return nil
}

// indexSpec is an index rendered for one dialect: its predicate is the full SQL
// WHERE text (an explicit predicate and the soft-delete scope combined). Both
// model-declared and live indexes are compared and rendered in this form.
type indexSpec struct {
	Name       string
	Table      string
	Columns    []string
	Unique     bool
	Where      string
	Constraint bool // live only: backed by a table-level UNIQUE constraint
	Opaque     bool // live only: has an expression key part that cannot be rebuilt
}

// liveRowsScoped reports whether d can scope a unique index to rows that are not
// soft-deleted: with a partial index (dialect.FeatPartialIndex) or a functional
// one (dialect.FeatFunctionalIndex). A server with neither (MariaDB, MySQL
// before 8.0.13) cannot, so a soft-delete model's unique index there is a plain
// unique index over all rows.
func liveRowsScoped(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatPartialIndex) || d.Features().Has(dialect.FeatFunctionalIndex)
}

// modelIndexSpecs renders the model's indexes for d.
func modelIndexSpecs(s *Schema, d dialect.Dialect) []indexSpec {
	out := make([]indexSpec, 0, len(s.Indexes))
	for _, ix := range s.Indexes {
		where := ix.Where
		if ix.LiveRowsOnly && liveRowsScoped(d) {
			scope := string(d.QuoteIdent(nil, s.SoftDelete.Column)) + " IS NULL"
			if where != "" {
				where = "(" + where + ") AND " + scope
			} else {
				where = scope
			}
		}
		out = append(out, indexSpec{Name: ix.Name, Table: s.Table, Columns: ix.Columns, Unique: ix.Unique, Where: where})
	}
	return out
}

// nullScope matches a canonical "<column> IS NULL" predicate — the soft-delete
// scope, which MySQL renders as a functional index.
var nullScope = regexp.MustCompile(`^([a-z0-9_$]+) is null$`)

// createIndexSQL renders the CREATE statement for spec. On a dialect without
// partial indexes (dialect.FeatPartialIndex) but with functional ones, a
// "<column> IS NULL" scope becomes a functional index that yields NULL (and so
// drops out of uniqueness) for rows outside the scope; any other predicate, or
// any predicate on a dialect with neither, is an error.
func createIndexSQL(d dialect.Dialect, spec indexSpec) (string, error) {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	var b strings.Builder
	b.WriteString("CREATE ")
	if spec.Unique {
		b.WriteString("UNIQUE ")
	}
	b.WriteString("INDEX " + q(spec.Name) + " ON " + q(spec.Table) + " (")
	if spec.Where != "" && !d.Features().Has(dialect.FeatPartialIndex) {
		if !d.Features().Has(dialect.FeatFunctionalIndex) {
			return "", fmt.Errorf("orm: index %q on %q has predicate %q, but this %s server has neither partial nor functional indexes", spec.Name, spec.Table, spec.Where, d.Name())
		}
		m := nullScope.FindStringSubmatch(canonicalSQL(spec.Where))
		if m == nil {
			return "", fmt.Errorf("orm: index %q on %q has predicate %q, but %s has no partial indexes", spec.Name, spec.Table, spec.Where, d.Name())
		}
		for i, c := range spec.Columns {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("(CASE WHEN " + q(m[1]) + " IS NULL THEN " + q(c) + " ELSE NULL END)")
		}
		b.WriteByte(')')
		return b.String(), nil
	}
	for i, c := range spec.Columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(q(c))
	}
	b.WriteByte(')')
	if spec.Where != "" {
		b.WriteString(" WHERE " + spec.Where)
	}
	return b.String(), nil
}

// dropIndexSQL renders the statement removing a live index. An index backing a
// UNIQUE table constraint is dropped through its constraint
// (dialect.FeatAlterUniqueConstraint); a dialect that cannot drop such a
// constraint in place (SQLite) gets a commented rebuild note instead.
func dropIndexSQL(d dialect.Dialect, spec indexSpec) string {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	if spec.Constraint {
		if !d.Features().Has(dialect.FeatAlterUniqueConstraint) {
			return "-- the UNIQUE table constraint behind " + spec.Name + " cannot be dropped in place — rebuild " + spec.Table + " without it"
		}
		return "ALTER TABLE " + q(spec.Table) + " DROP CONSTRAINT " + q(spec.Name) + ";"
	}
	if d.Features().Has(dialect.FeatDropIndexOnTable) {
		return "DROP INDEX " + q(spec.Name) + " ON " + q(spec.Table) + ";"
	}
	return "DROP INDEX " + q(spec.Name) + ";"
}

// recreateIndexSQL renders the statement restoring a live index (the down side
// of a migration that replaces it).
func recreateIndexSQL(d dialect.Dialect, spec indexSpec) string {
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	if spec.Opaque {
		return "-- restore expression index " + spec.Name + " on " + spec.Table + " manually"
	}
	if spec.Constraint {
		if !d.Features().Has(dialect.FeatAlterUniqueConstraint) {
			return "-- restore the UNIQUE table constraint behind " + spec.Name + " by rebuilding " + spec.Table
		}
		cols := make([]string, len(spec.Columns))
		for i, c := range spec.Columns {
			cols[i] = q(c)
		}
		return "ALTER TABLE " + q(spec.Table) + " ADD CONSTRAINT " + q(spec.Name) + " UNIQUE (" + strings.Join(cols, ", ") + ");"
	}
	stmt, err := createIndexSQL(d, spec)
	if err != nil {
		return "-- restore index " + spec.Name + " on " + spec.Table + " manually: " + err.Error()
	}
	return stmt + ";"
}

// sameColumns reports whether two indexes key the same columns in the same order.
func sameColumns(a, b []string) bool {
	return slices.EqualFunc(a, b, strings.EqualFold)
}

// samePredicate reports whether two predicates are equivalent: equal once both
// are in canonicalSQL form. An empty predicate (a full index) equals only another
// empty one.
func samePredicate(a, b string) bool {
	return canonicalSQL(a) == canonicalSQL(b)
}
