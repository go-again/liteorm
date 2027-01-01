package orm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// ColumnInfo describes a live database column. [IntrospectColumnTypes] fills Name
// and Type only; [IntrospectColumns] and [IntrospectAllColumns] fill
// every field where the dialect reports them.
type ColumnInfo struct {
	Name    string // the column name
	Type    string // the column type as the catalog reports it
	NotNull bool   // the column is NOT NULL
	// Default is the default as the catalog reports it: its SQL, except that MySQL
	// and MariaDB give a constant's value, without quotes, and a BINARY or VARBINARY
	// column's in hex with every byte, 0x…, read from the table where the catalog
	// can't tell them all ([dialect.ColumnDefaultReader]). nil when the column has no
	// default.
	Default *string
	PKPos   int // the 1-based position in the primary key; 0 when not part of it
}

// ForeignKey describes one foreign-key column discovered from the live catalog:
// FromColumn (in the referencing table) references RefTable(RefColumn).
type ForeignKey struct {
	FromColumn string // the referencing column
	RefTable   string // the referenced table
	RefColumn  string // the referenced column
	// OnDelete and OnUpdate are what the constraint does to the row when the referenced row
	// is deleted or its key changes. An action nobody named is ForeignKeyNoAction, or
	// ForeignKeyRestrict where the server calls it that; the zero value says that the dialect
	// doesn't report it.
	OnDelete, OnUpdate ForeignKeyAction
	// Name is the constraint's name, given or made up by the server. A constraint of several
	// columns has a ForeignKey for each, with the same name. It is "" where the dialect
	// doesn't report it, as SQLite's catalog doesn't, whatever name CREATE TABLE gave.
	Name string
}

// IntrospectTables lists the base tables of the connected database via the
// dialect's [dialect.TableLister] capability.
func IntrospectTables(ctx context.Context, sess liteorm.Session) ([]string, error) {
	tl, ok := sess.Dialect().(dialect.TableLister)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support table listing", sess.Dialect().Name()))
	}
	rows, err := sess.Query(ctx, tl.TablesQuery())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return listed(out, rows.Err())
}

// listed returns list and err, with an empty list in place of a nil one unless there is an
// error.
func listed[E any](list []E, err error) ([]E, error) {
	if err == nil && list == nil {
		list = []E{}
	}
	return list, err
}

// IntrospectColumns lists the columns of table with their nullability,
// default and primary-key position, in table order, via the dialect's
// [dialect.ColumnIntrospector], for schema browsers and admin tooling. A dialect
// without it is an error that matches liteorm.ErrUnsupported; [IntrospectColumnTypes]
// may still list names and types there. The type is the catalog's full column type, which on MySQL carries the
// length or display width ("varchar(64)"). A default the catalog can't report in
// full is read from the table, in one more query.
func IntrospectColumns(ctx context.Context, sess liteorm.Session, table string) ([]ColumnInfo, error) {
	ci, ok := sess.Dialect().(dialect.ColumnIntrospector)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support column introspection beyond names and types", sess.Dialect().Name()))
	}
	rows, err := sess.Query(ctx, ci.ColumnsFullQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ColumnInfo
	for rows.Next() {
		var (
			name, typ string
			notnull   int64
			dflt      sql.NullString
			pk        int64
		)
		if err := rows.Scan(&name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		c := ColumnInfo{Name: name, Type: typ, NotNull: notnull != 0, PKPos: int(pk)}
		if dflt.Valid {
			v := dflt.String
			c.Default = &v
		}
		out = append(out, c)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	if err := readLossyDefaults(ctx, sess, table, out); err != nil {
		return nil, err
	}
	return listed(out, nil)
}

// IntrospectAllColumns returns rich column metadata for EVERY base table in a
// single query via the dialect's [dialect.AllColumnsIntrospector], keyed by table
// name — so a schema browser scales to hundreds of tables with one round trip. A dialect
// without the capability is an error that matches liteorm.ErrUnsupported; read table by
// table with [IntrospectColumns] there. A
// default the catalog can't report in full is read from its table, in one more
// query for each table that has one.
func IntrospectAllColumns(ctx context.Context, sess liteorm.Session) (map[string][]ColumnInfo, error) {
	ai, ok := sess.Dialect().(dialect.AllColumnsIntrospector)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support column introspection of all tables", sess.Dialect().Name()))
	}
	rows, err := sess.Query(ctx, ai.AllColumnsFullQuery())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]ColumnInfo{}
	for rows.Next() {
		var (
			tbl, name, typ string
			notnull        int64
			dflt           sql.NullString
			pk             int64
		)
		if err := rows.Scan(&tbl, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		c := ColumnInfo{Name: name, Type: typ, NotNull: notnull != 0, PKPos: int(pk)}
		if dflt.Valid {
			v := dflt.String
			c.Default = &v
		}
		out[tbl] = append(out[tbl], c)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	for _, tbl := range slices.Sorted(maps.Keys(out)) {
		if err := readLossyDefaults(ctx, sess, tbl, out[tbl]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// closeRows closes rows once read to the end, so another query can run on the
// connection, and returns the error that ended the reading, or the close's.
func closeRows(rows liteorm.Rows) error {
	return errors.Join(rows.Err(), rows.Close())
}

// readLossyDefaults replaces each default of cols, the columns of table, that the
// dialect's catalog may not report in full ([dialect.ColumnDefaultReader]) with the
// one read from the table, in one query.
func readLossyDefaults(ctx context.Context, sess liteorm.Session, table string, cols []ColumnInfo) error {
	r, ok := sess.Dialect().(dialect.ColumnDefaultReader)
	if !ok {
		return nil
	}
	var names []string
	var at []int
	for i, c := range cols {
		if c.Default != nil && r.CatalogDefaultLossy(c.Type, *c.Default) {
			names = append(names, c.Name)
			at = append(at, i)
		}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := sess.Query(ctx, r.ColumnDefaultsQuery(table, names))
	if err != nil {
		return fmt.Errorf("orm: reading the defaults of %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("orm: reading the defaults of %s: %w", table, err)
		}
		return fmt.Errorf("orm: reading the defaults of %s: no row", table)
	}
	vals := make([]sql.NullString, len(names))
	dest := make([]any, len(names))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return fmt.Errorf("orm: reading the defaults of %s: %w", table, err)
	}
	for i, v := range vals {
		if v.Valid {
			cols[at[i]].Default = &v.String
		}
	}
	return closeRows(rows)
}

// IntrospectAllForeignKeys returns the foreign keys of EVERY base table in a single
// query via the dialect's [dialect.ForeignKeyIntrospector], keyed by referencing
// table name, the columns of one constraint in its order. The map is empty when no table
// has one. A dialect without the capability is an error that matches
// liteorm.ErrUnsupported.
func IntrospectAllForeignKeys(ctx context.Context, sess liteorm.Session) (map[string][]ForeignKey, error) {
	fi, ok := sess.Dialect().(dialect.ForeignKeyIntrospector)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support foreign-key introspection", sess.Dialect().Name()))
	}
	rows, err := sess.Query(ctx, fi.ForeignKeysQuery())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := map[string][]ForeignKey{}
	for rows.Next() {
		var tbl, onDelete, onUpdate string
		var fk ForeignKey
		dest := []any{&tbl, &fk.FromColumn, &fk.RefTable, &fk.RefColumn, &onDelete, &onUpdate, &fk.Name}
		if err := rows.Scan(dest[:min(len(names), len(dest))]...); err != nil {
			return nil, err
		}
		fk.OnDelete, _ = parseForeignKeyAction(onDelete)
		fk.OnUpdate, _ = parseForeignKeyAction(onUpdate)
		out[tbl] = append(out[tbl], fk)
	}
	return out, rows.Err()
}

// IntrospectColumnTypes lists the names and types of the existing columns of table,
// in table order, via the dialect's [dialect.Introspector] capability; the other
// fields of each ColumnInfo are zero (see [IntrospectColumns]). The type is
// the one AutoMigrate and [Diff] compare against the model. It returns an
// empty slice if the table does not exist.
func IntrospectColumnTypes(ctx context.Context, sess liteorm.Session, table string) ([]ColumnInfo, error) {
	intro, ok := sess.Dialect().(dialect.Introspector)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support introspection", sess.Dialect().Name()))
	}
	rows, err := sess.Query(ctx, intro.ColumnsQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ColumnInfo
	for rows.Next() {
		var c ColumnInfo
		if err := rows.Scan(&c.Name, &c.Type); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return listed(out, rows.Err())
}

// introspectIndexNames lists the names of the indexes on table via the
// dialect's IndexIntrospector capability, the primary key's included. It
// errors when the dialect cannot list indexes.
func introspectIndexNames(ctx context.Context, sess liteorm.Session, table string) ([]string, error) {
	intro, ok := sess.Dialect().(dialect.IndexIntrospector)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: dialect %q does not support index introspection", sess.Dialect().Name()))
	}
	return readNames(ctx, sess, intro.IndexesQuery(table))
}

// readNames returns the one column of a catalog query.
func readNames(ctx context.Context, sess liteorm.Session, query string) ([]string, error) {
	rows, err := sess.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// IndexInfo describes one live index by definition. Indexes backing the primary
// key are not reported.
type IndexInfo struct {
	Name string // the index name
	// Columns are the key columns in order. An expression key part that is not
	// a plain column appears as "(<expression>)". An index without key columns,
	// such as a SQL Server columnstore or XML index, lists the columns it covers,
	// in table order.
	//
	// An index of another kind than CREATE INDEX builds, which keeps no order or
	// no key (a Postgres hash, GIN, GiST or BRIN index, a MySQL FULLTEXT, SPATIAL
	// or VECTOR index, a SQL Server columnstore, XML or spatial index), never
	// equals a model index, so AutoMigrate creates a model index on the same
	// columns beside it, and Diff reports it with RemovedIndexes, or with
	// ChangedIndexes when it has a model index's name.
	Columns []string
	Unique  bool // a unique index
	// Where is the partial-index predicate as the catalog reports it, empty for
	// a full index. On MySQL, a functional index whose every key part is
	// CASE WHEN <c> IS NULL THEN <col> ELSE NULL END — the shape AutoMigrate
	// builds for a soft-delete unique index — is reported as the plain columns
	// with Where "<c> IS NULL", so it compares equal to its partial-index form.
	Where string
	// Constraint reports an index backing a UNIQUE table constraint (dropped
	// through the constraint, not DROP INDEX).
	Constraint bool
	// Expression reports a key part that is not a plain column (after the MySQL
	// decoding above). Such an index can't be compared by definition: AutoMigrate
	// matches it by name only and never reports it as changed or removed.
	Expression bool

	nulls      []nullOrder // where each key part keeps NULLs, where the dialect tells
	desc       []bool      // the key parts kept in descending order
	prefix     []int       // the prefix length of each key part, 0 for the whole column
	otherKind  bool        // the index is of another kind than CREATE INDEX builds (see Columns)
	properties indexProperties
}

// IntrospectIndexes describes every non-primary-key index on table via the
// dialect's [dialect.IndexDefinitionIntrospector] capability. A missing table
// yields no indexes. On a dialect that can only list index names
// ([dialect.IndexIntrospector]), each IndexInfo carries the name alone and the
// index backing the primary key may be listed too. It errors when the dialect
// can do neither.
func IntrospectIndexes(ctx context.Context, sess liteorm.Session, table string) ([]IndexInfo, error) {
	intro, ok := sess.Dialect().(dialect.IndexDefinitionIntrospector)
	if !ok {
		names, err := introspectIndexNames(ctx, sess, table)
		if err != nil {
			return nil, err
		}
		out := make([]IndexInfo, len(names))
		for i, n := range names {
			out[i] = IndexInfo{Name: n}
		}
		return out, nil
	}
	rows, err := sess.Query(ctx, intro.IndexDefinitionsQuery(table))
	if err != nil {
		return nil, err
	}
	prefixes := sqlgen.SchemaRules(sess.Dialect()).IndexPrefixLength
	defer func() { _ = rows.Close() }()
	var out []IndexInfo
	pos := map[string]int{}
	exprs := map[string][]string{}
	for rows.Next() {
		var (
			name           string
			seq            sql.NullInt64
			uniq, cns      int64
			desc           int64
			col, expr, prd sql.NullString
			nulls          sql.NullInt64

			opts, kind, tail, lost, rule sql.NullString
		)
		if err := rows.Scan(&name, &seq, &col, &expr, &uniq, &cns, &prd, &nulls, &desc, &opts, &kind, &tail, &lost, &rule); err != nil {
			return nil, err
		}
		i, seen := pos[name]
		if !seen {
			i = len(out)
			pos[name] = i
			out = append(out, IndexInfo{Name: name, Unique: uniq != 0, Constraint: cns != 0, Where: strings.TrimSpace(prd.String),
				properties: indexProperties{kind: kind.String, tail: tail.String, lost: lost.String}})
		}
		order := nullsUnknown
		if nulls.Valid {
			order = nullsHigh
			if nulls.Int64 != 0 {
				order = nullsLow
			}
		}
		out[i].otherKind = out[i].otherKind || !seq.Valid
		out[i].nulls = append(out[i].nulls, order)
		out[i].desc = append(out[i].desc, desc != 0)
		prefix := 0
		if m := prefixLength.FindStringSubmatch(opts.String); m != nil && prefixes {
			prefix, _ = strconv.Atoi(m[1])
			opts.String = ""
		}
		out[i].prefix = append(out[i].prefix, prefix)
		out[i].properties.opts = append(out[i].properties.opts, opts.String)
		if rule.Valid && !slices.Contains(out[i].properties.rules, rule.String) {
			out[i].properties.rules = append(out[i].properties.rules, rule.String)
		}
		switch {
		case col.Valid && col.String != "":
			out[i].Columns = append(out[i].Columns, col.String)
		case expr.Valid && expr.String != "":
			out[i].Columns = append(out[i].Columns, "("+expr.String+")")
			exprs[name] = append(exprs[name], expr.String)
		default:
			out[i].Columns = append(out[i].Columns, "(<expression>)")
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if e := exprs[out[i].Name]; len(e) == len(out[i].Columns) && out[i].Where == "" {
			if cols, prefix, scope, ok := liveRowsKeys(e, syntaxOf(sess.Dialect())); ok {
				out[i].Columns, out[i].prefix, out[i].Where = cols, prefix, scope+" IS NULL"
			}
		}
		out[i].Expression = slices.ContainsFunc(out[i].Columns, func(c string) bool { return strings.HasPrefix(c, "(") })
	}
	return listed(out, nil)
}

// prefixLength matches the opts value of a key part with a prefix length.
var prefixLength = regexp.MustCompile(`^\((\d+)\)$`)

// liveRowsKey matches a canonical CASE WHEN <scope> IS NULL THEN <col> ELSE
// NULL END key part — a column constrained only while <scope> is NULL — and
// liveRowsPrefixKey one that yields LEFT(<col>, <n>).
var (
	liveRowsKey       = regexp.MustCompile(`^case when \(?` + canonicalIdent + ` is null\)? then \(?` + canonicalIdent + `\)? else null end$`)
	liveRowsPrefixKey = regexp.MustCompile(`^case when \(?` + canonicalIdent + ` is null\)? then \(?left ?\( ?` + canonicalIdent + ` ?, ?(\d+) ?\)\)? else null end$`)
)

// liveRowsKeys decodes an all-functional index whose every key part is the
// live-rows CASE shape over one shared scope column. prefix is the prefix length of
// each column, 0 for a whole one.
func liveRowsKeys(exprs []string, syn sqlSyntax) (cols []string, prefix []int, scope string, ok bool) {
	for _, e := range exprs {
		sql, n := canonicalSQL(e, syn), 0
		m := liveRowsKey.FindStringSubmatch(sql)
		if m == nil {
			if m = liveRowsPrefixKey.FindStringSubmatch(sql); m != nil {
				n, _ = strconv.Atoi(m[3])
			}
		}
		if m == nil || (scope != "" && scope != m[1]) {
			return nil, nil, "", false
		}
		scope = m[1]
		cols = append(cols, identName(m[2]))
		prefix = append(prefix, n)
	}
	return cols, prefix, scope, len(cols) > 0
}

// columnsOf lists the columns of table as IntrospectColumns does, and with names and types
// alone on a dialect that tells no more.
func columnsOf(ctx context.Context, sess liteorm.Session, table string) ([]ColumnInfo, error) {
	if _, ok := sess.Dialect().(dialect.ColumnIntrospector); !ok {
		return IntrospectColumnTypes(ctx, sess, table)
	}
	return IntrospectColumns(ctx, sess, table)
}

// foreignKeysOf is IntrospectAllForeignKeys, with no key on a dialect that can't tell.
func foreignKeysOf(ctx context.Context, sess liteorm.Session) (map[string][]ForeignKey, error) {
	if _, ok := sess.Dialect().(dialect.ForeignKeyIntrospector); !ok {
		return nil, nil
	}
	return IntrospectAllForeignKeys(ctx, sess)
}

// tryIntrospect lists the columns of table for AutoMigrate. No columns and no
// error means the table is to be created: it does not exist, or the dialect
// has no [dialect.Introspector] to tell. A failed catalog read is an error
// naming the table, never taken for an absent table.
func tryIntrospect(ctx context.Context, sess liteorm.Session, table string) ([]ColumnInfo, error) {
	if _, ok := sess.Dialect().(dialect.Introspector); !ok {
		return nil, nil
	}
	cols, err := IntrospectColumnTypes(ctx, sess, table)
	if err != nil {
		return nil, fmt.Errorf("orm: reading the columns of %q: %w", table, err)
	}
	return cols, nil
}

// ColumnChange is a column whose type the model changed relative to the live
// table. From is the live (catalog) type, To is the model's type. Type changes are
// always reviewable-only — never auto-applied.
type ColumnChange struct {
	Column string // the column name
	From   string // the live (catalog) type
	To     string // the model's type
}

// IndexChange is a live index the model supersedes: one with the model index's
// columns and uniqueness but a different predicate (e.g. a full unique index
// where the soft-delete model declares a partial one), another direction of a key
// column, another prefix length (see Index.PrefixLengths), a rule no model declares
// (NULLS NOT DISTINCT) or, on Postgres, another order of NULLs than typed ORDER BY
// terms ask for, or one with the model index's name but a different definition,
// such as one of another kind than CREATE INDEX builds (see IndexInfo.Columns).
// AutoMigrate leaves it in place and logs a warning, or an Info line where only the
// order of NULLs differs, unless WithReplaceChangedIndexes lets it replace the index.
type IndexChange struct {
	Table string    // the table both indexes are on
	Live  IndexInfo // the index in the database
	Model Index     // the model index that replaces it
	// Difference says how Live differs from Model as the dialect builds it: the
	// key columns, the uniqueness, the predicate, the kind of index, the direction
	// and the order of NULLs, those that differ, such as
	// `predicate: live none, model "deleted_at" IS NULL`. Its wording is for
	// people, not for parsing.
	Difference string
	// Kept says why WithReplaceChangedIndexes leaves Live in place too, for people as
	// well: on SQLite it backs a UNIQUE table constraint, or it is a unique index that
	// refuses other rows than Model, with NULLS NOT DISTINCT or a prefix length where
	// Model declares none. It is
	// empty for an index that option replaces, or refuses with an error.
	Kept string
}

// Changes is a schema diff between the model T and the live table.
type Changes struct {
	Table   string       // the model's table
	Added   []*Field     // in the model, missing in the DB (additive)
	Removed []ColumnInfo // in the DB, missing from the model (destructive to drop); Name and Type only
	// Changed are the columns present on both sides with a different type
	// (reviewable; AutoMigrate leaves them alone). A table another tool created
	// usually lists some, where that tool picked another type for the same Go
	// type: datetime(3) for DATETIME(6), or varchar(n) for TEXT.
	Changed []ColumnChange
	// AddedIndexes are model indexes with no equivalent live index — what
	// AutoMigrate creates. A live index is equivalent when it has the same
	// ordered columns, uniqueness, predicate, directions and order of NULLs, under
	// any name.
	AddedIndexes []Index
	// ChangedIndexes are live indexes the model supersedes (reviewable only).
	ChangedIndexes []IndexChange
	// RemovedIndexes are live indexes no model index matches (destructive to
	// drop, so only ever emitted commented out). An expression index, and a
	// non-unique index whose first key column is a foreign-key column, are not
	// listed.
	RemovedIndexes []IndexInfo
}

// Empty reports whether the model and the live table already agree.
func (c Changes) Empty() bool {
	return len(c.Added) == 0 && len(c.Removed) == 0 && len(c.Changed) == 0 &&
		len(c.AddedIndexes) == 0 && len(c.ChangedIndexes) == 0 && len(c.RemovedIndexes) == 0
}

// Diff compares the model T against the live table's columns and indexes. It doesn't compare
// foreign keys: [GenerateMigration] notes a declared constraint that the table lacks or has
// with other actions, and AutoMigrate logs it.
// Index changes need index introspection: with [dialect.IndexDefinitionIntrospector]
// indexes are matched by definition; with only [dialect.IndexIntrospector], by
// name (and ChangedIndexes stays empty); with neither, no index changes are reported.
func Diff[T any](ctx context.Context, sess liteorm.Session) (Changes, error) {
	s, err := SchemaOf[T]()
	if err == nil {
		err = s.storableOn(sess)
	}
	if err != nil {
		return Changes{}, err
	}
	ch, _, err := diffSchema(ctx, sess, s)
	return ch, err
}

// diffSchema is Diff for a resolved schema; it also returns the index plan so
// GenerateMigration can render the index changes.
func diffSchema(ctx context.Context, sess liteorm.Session, s *Schema) (Changes, indexPlan, error) {
	existing, err := IntrospectColumnTypes(ctx, sess, s.Table)
	if err != nil {
		return Changes{}, indexPlan{}, err
	}
	if err := checkEmbeddedIDs(ctx, sess, s); err != nil {
		return Changes{}, indexPlan{}, err
	}
	d := sess.Dialect()
	model := map[string]bool{}
	ch := Changes{Table: s.Table}
	have := map[string]bool{}
	dbType := map[string]string{}
	for _, c := range existing {
		have[strings.ToLower(c.Name)] = true
		dbType[strings.ToLower(c.Name)] = c.Type
	}
	for _, f := range s.Fields {
		key := strings.ToLower(f.Column)
		model[key] = true
		if f.NoMigrate {
			continue
		}
		if !have[key] {
			ch.Added = append(ch.Added, f)
			continue
		}
		// Present on both sides — flag a type change (reviewable only, conservative).
		if from := dbType[key]; fieldTypeChanged(d, f, from) {
			ch.Changed = append(ch.Changed, ColumnChange{Column: f.Column, From: from, To: columnType(f, d)})
		}
	}
	for _, c := range existing {
		if !model[strings.ToLower(c.Name)] {
			ch.Removed = append(ch.Removed, c)
		}
	}
	plan, err := planIndexes(ctx, sess, s, d)
	if err != nil {
		return Changes{}, indexPlan{}, err
	}
	for _, c := range plan.create {
		ch.AddedIndexes = append(ch.AddedIndexes, c.model)
	}
	for _, c := range plan.changed {
		ch.ChangedIndexes = append(ch.ChangedIndexes, c.change(s.Table, d))
	}
	if ch.RemovedIndexes, err = unmatchedIndexes(ctx, sess, s, plan.unclaimed); err != nil {
		return Changes{}, indexPlan{}, err
	}
	return ch, plan, nil
}

// GenerateMigration computes the diff for T and returns reviewable up/down SQL —
// it does NOT execute anything (the two-track model: additive changes auto-apply
// via AutoMigrate; destructive ones are emitted here for review). Added columns
// become ADD/DROP; removed columns become a commented destructive DROP at the end, and a type
// change a commented ALTER that keeps the rest of the live column's definition. Added
// indexes become CREATE/DROP INDEX; a superseded live index becomes DROP of the
// live index plus CREATE of the model's (one ALTER TABLE on a dialect with
// dialect.SchemaRules.AlterTableIndexes), and the down SQL restores it, unless a foreign key
// needs the live index or it has a property that can't be restored (see
// WithReplaceChangedIndexes): then both are commented out behind a note saying why;
// a live index the model doesn't declare becomes a commented destructive DROP. A foreign key
// constraint that a relation's tag declares, and that the live table lacks or has with other
// actions, is only noted in a comment. Down
// statements are in reverse order of the up statements they undo.
//
// It is an error when T has no table yet, which AutoMigrate creates.
func GenerateMigration[T any](ctx context.Context, sess liteorm.Session) (up, down string, err error) {
	s, err := SchemaOf[T]()
	if err == nil {
		err = s.storableOn(sess)
	}
	if err != nil {
		return "", "", err
	}
	d := sess.Dialect()
	if err := checkNameLengths(s, d); err != nil {
		return "", "", err
	}
	live, err := tryIntrospect(ctx, sess, s.Table)
	if err != nil {
		return "", "", err
	}
	if len(live) == 0 {
		return "", "", fmt.Errorf("orm: there is no table %q to change: GenerateMigration writes the difference between a table and its model; create the table with AutoMigrate, or with a CREATE TABLE of your own", s.Table)
	}
	if err := checkColumnTypes(s, d, live); err != nil {
		return "", "", err
	}
	ch, plan, err := diffSchema(ctx, sess, s)
	if err != nil {
		return "", "", err
	}
	var refs referencedIndexes
	if len(plan.changed) > 0 {
		if refs, err = readReferencedIndexes(ctx, sess, s.Table); err != nil {
			return "", "", err
		}
	}
	idx, err := indexSteps(d, s.Table, plan, ch.RemovedIndexes, refs)
	if err != nil {
		return "", "", err
	}
	cols, err := columnSteps(ctx, sess, s, ch)
	if err != nil {
		return "", "", err
	}
	drops, err := dropColumnSteps(ctx, sess, s, ch)
	if err != nil {
		return "", "", err
	}
	declared, err := declaredForeignKeys(ctx, sess, s)
	if err != nil {
		return "", "", err
	}
	drifted, err := driftedForeignKeys(ctx, sess, declared)
	if err != nil {
		return "", "", err
	}
	var fks []migrationStep
	for _, f := range drifted {
		do := "change it yourself"
		if f.live == nil && addsConstraints(d) {
			do = "add it yourself, or let AutoMigrate do it with orm.WithMissingForeignKeys"
		}
		fks = append(fks, migrationStep{up: commentLine(f.String() + "; " + do)})
	}
	up, down = renderMigration(slices.Concat(cols, idx, drops, fks))
	return up, down, nil
}

// commentLine renders text as one SQL comment line. Text from the catalog (a
// name, a type, a predicate) may hold any character, so a line break or other
// control character in it is written as its escape, such as \n, and can't end
// the comment.
func commentLine(text string) string {
	var b strings.Builder
	b.WriteString(sqlComment)
	for _, r := range text {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Lines of a generated migration that are notes, not statements to run, start
// with sqlComment; a statement that loses data is commented out behind
// destructiveNote, for review.
const (
	sqlComment      = "-- "
	destructiveNote = "destructive (review before applying): "
)

// migrationStep is one line of a generated migration's up script and the line
// of its down script that undoes it; down is empty when there is nothing to
// undo.
type migrationStep struct {
	up, down string
}

// commented returns st with each line that is a statement commented out.
func (st migrationStep) commented() migrationStep {
	note := func(line string) string {
		if strings.HasPrefix(line, sqlComment) {
			return line
		}
		return commentLine(line)
	}
	return migrationStep{up: note(st.up), down: note(st.down)}
}

// renderMigration joins the steps' up lines in order and their down lines in
// reverse order, so the down script undoes the up script from its end.
func renderMigration(steps []migrationStep) (up, down string) {
	ups := make([]string, 0, len(steps))
	var downs []string
	for _, st := range steps {
		ups = append(ups, st.up)
		if st.down != "" {
			downs = append(downs, st.down)
		}
	}
	slices.Reverse(downs)
	return strings.Join(ups, "\n"), strings.Join(downs, "\n")
}

// columnSteps renders the added columns of ch (or a note when one would duplicate a
// live column under its other naming), then the type changes.
func columnSteps(ctx context.Context, sess liteorm.Session, s *Schema, ch Changes) ([]migrationStep, error) {
	d := sess.Dialect()
	var steps []migrationStep
	claimed := modelColumns(s)
	live := maps.Clone(claimed) // the table's columns: the model's minus Added, plus Removed
	for _, f := range ch.Added {
		delete(live, strings.ToLower(f.Column))
	}
	for _, c := range ch.Removed {
		live[strings.ToLower(c.Name)] = true
	}
	fks, err := foreignKeysFor(s, migrateConfig{})
	if err != nil {
		return nil, err
	}
	typed, err := withKeyTypes(ctx, sess, s, fks, func(f *Field) bool { return slices.Contains(ch.Added, f) })
	if err != nil {
		return nil, err
	}
	for _, f := range inAddOrder(ch.Added) {
		if v, ok := namingVariant(f, live, claimed); ok {
			steps = append(steps, migrationStep{up: commentLine("naming collision (not added): " + namingCollisionError(s.Table, f, v).Error())})
			continue
		}
		steps = append(steps, migrationStep{
			up:   addColumnSQL(s.Table, typed.fieldByColumn(f.Column), d) + ";",
			down: dropColumnSQL(s.Table, f.Column, f.HasDefault || f.Check != "", d) + ";",
		})
	}
	for _, cc := range ch.Changed {
		change, undo, err := retypeColumnSQL(ctx, sess, s.Table, cc)
		if err != nil {
			return nil, err
		}
		steps = append(steps, migrationStep{
			up:   commentLine("reviewable type change (" + cc.From + " -> " + cc.To + "): " + change),
			down: commentLine(undo),
		})
	}
	return steps, nil
}

// dropColumnSteps renders the removed columns of ch. They go after the index changes: most
// servers refuse to drop a column that an index has, and the others drop the index with it.
func dropColumnSteps(ctx context.Context, sess liteorm.Session, s *Schema, ch Changes) ([]migrationStep, error) {
	d := sess.Dialect()
	var constrained []string
	if cd, ok := d.(constraintDropper); ok && len(ch.Removed) > 0 {
		var err error
		if constrained, err = readNames(ctx, sess, cd.ConstrainedColumnsQuery(s.Table)); err != nil {
			return nil, fmt.Errorf("orm: reading the constraints of %q: %w", s.Table, err)
		}
	}
	var steps []migrationStep
	for _, c := range ch.Removed {
		steps = append(steps, migrationStep{
			up:   commentLine(destructiveNote + dropColumnSQL(s.Table, c.Name, slices.Contains(constrained, c.Name), d) + ";"),
			down: commentLine("restore column " + c.Name + " (" + c.Type + ") manually"),
		})
	}
	return steps, nil
}

// indexSteps renders the index changes of plan: each superseded live index
// dropped and the model's created in its place, then the model indexes to
// create, then the live indexes the model drops (removed), commented out. A
// replacement that is refused (see refuseReplacement) is commented out too.
func indexSteps(d dialect.Dialect, table string, plan indexPlan, removed []IndexInfo, refs referencedIndexes) ([]migrationStep, error) {
	var steps []migrationStep
	for _, c := range plan.changed {
		replace, err := replacementSteps(d, c)
		if err != nil {
			return nil, err
		}
		if droppable(d, c.live) {
			if r := refuseReplacement(d, c, refs); r.why != "" {
				steps = append(steps, migrationStep{up: commentLine(r.why + "; " + r.script)})
				for i, st := range replace {
					replace[i] = st.commented()
				}
			}
		}
		steps = append(steps, replace...)
	}
	for _, c := range plan.create {
		create, err := createIndexSQL(d, c.spec)
		if err != nil {
			return nil, err
		}
		steps = append(steps, migrationStep{up: create + ";", down: dropIndexSQL(d, c.spec)})
	}
	for _, l := range removed {
		spec := liveIndexSpec(table, l)
		drop := dropIndexSQL(d, spec)
		if !strings.HasPrefix(drop, sqlComment) {
			drop = commentLine(destructiveNote + drop)
		}
		restore := recreateIndexSQL(d, spec)
		if note, ok := strings.CutPrefix(restore, sqlComment); ok { // no statement restores it
			restore = commentLine("if dropped: " + note)
		} else {
			restore = commentLine("if dropped, restore with: " + restore)
		}
		steps = append(steps, migrationStep{up: drop, down: restore})
	}
	return steps, nil
}

// replacementSteps renders the replacement of c's live index with the model's: one
// statement each way on a dialect with dialect.SchemaRules.AlterTableIndexes, where an
// index a foreign key needs can't be dropped before its successor exists, else a
// DROP and a CREATE.
func replacementSteps(d dialect.Dialect, c plannedIndex) ([]migrationStep, error) {
	if !sqlgen.SchemaRules(d).AlterTableIndexes || !droppable(d, c.live) {
		create, err := createIndexSQL(d, c.spec)
		if err != nil {
			return nil, err
		}
		return []migrationStep{
			{up: dropIndexSQL(d, c.live), down: recreateIndexSQL(d, c.live)},
			{up: create + ";", down: dropIndexSQL(d, c.spec)},
		}, nil
	}
	up, _, err := replaceIndexSQL(d, c.live, c.spec)
	if err != nil {
		return nil, err
	}
	st := migrationStep{up: up[0] + ";"}
	if unrestorable(d, c.live) != "" {
		st.down = recreateIndexSQL(d, c.live) // the note that says so
	} else if down, _, err := replaceIndexSQL(d, c.spec, c.live); err != nil {
		return nil, err
	} else {
		st.down = down[0] + ";"
	}
	return []migrationStep{st}, nil
}

// columnRetyper is implemented by a dialect that changes a column's type in place with a
// statement that has to repeat the rest of the column's definition, or it is reset.
type columnRetyper interface {
	// RetypeQuery returns a query for one row of what RetypeSQL has to know of column.
	RetypeQuery(table, column string) string
	// RetypeSQL returns the statement that changes column's type to newType and nothing
	// else, and the one that undoes it, "" when live doesn't tell. live is the row, and ok
	// is false when it doesn't describe the column.
	RetypeSQL(table, column, newType string, live []sql.NullString) (stmt, undo string, ok bool)
}

// retypeColumnSQL returns the SQL that changes the type of a column of table as cc says,
// and the SQL, or the note, for the way back. It is only ever emitted commented out by
// GenerateMigration (a type change is never auto-applied); a dialect that can't change a
// column type in place (SQLite) gets a manual-rebuild note.
func retypeColumnSQL(ctx context.Context, sess liteorm.Session, table string, cc ColumnChange) (change, undo string, err error) {
	revert := "revert " + cc.Column + " to " + cc.From
	d := sess.Dialect()
	if r, ok := d.(columnRetyper); ok {
		live, err := readTextRow(ctx, sess, r.RetypeQuery(table, cc.Column))
		if err != nil {
			return "", "", fmt.Errorf("orm: reading the definition of %s.%s: %w", table, cc.Column, err)
		}
		if stmt, back, ok := r.RetypeSQL(table, cc.Column, cc.To, live); ok {
			if back == "" {
				return stmt + ";", revert + " manually", nil
			}
			return stmt + ";", revert + ": " + back + ";", nil
		}
	}
	if a, ok := d.(dialect.ColumnTypeAlterer); ok {
		return a.AlterColumnTypeSQL(table, cc.Column, cc.To) + ";", revert + " manually", nil
	}
	return "the column type cannot be changed in place — rebuild " + table + " to change " + cc.Column + " to " + cc.To + ";", revert + " manually", nil
}

// readTextRow returns the first row of query, each value as text; nil when there is none.
func readTextRow(ctx context.Context, sess liteorm.Session, query string) ([]sql.NullString, error) {
	rows, err := sess.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, rows.Err()
	}
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	row := make([]sql.NullString, len(cols))
	dest := make([]any, len(cols))
	for i := range row {
		dest[i] = &row[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, err
	}
	return row, closeRows(rows)
}

// defaultFiller is implemented by a dialect on which a column added with a default is NULL
// in the rows that exist, unless a clause after the default says otherwise.
type defaultFiller interface {
	// FillDefaultSQL returns that clause.
	FillDefaultSQL() string
}

// inAddOrder returns the fields whose columns are added to a table in the order to add them:
// those with a CHECK last, since it may name another of them.
func inAddOrder(fields []*Field) []*Field {
	checked := func(f *Field) bool { return f.Check != "" }
	return append(slices.DeleteFunc(slices.Clone(fields), checked), slices.DeleteFunc(slices.Clone(fields), func(f *Field) bool { return !checked(f) })...)
}

// addColumnSQL renders the statement that adds f's column to table, with its default, which
// the rows that exist get on every dialect, and its CHECK, which they have to meet. Without a
// default those rows have NULL, so NOT NULL is left out then.
func addColumnSQL(table string, f *Field, d dialect.Dialect) string {
	var b strings.Builder
	b.WriteString("ALTER TABLE ")
	b.Write(d.QuoteIdent(nil, table))
	if sqlgen.SchemaRules(d).AddColumnKeyword {
		b.WriteString(" ADD COLUMN ")
	} else {
		b.WriteString(" ADD ") // T-SQL: ALTER TABLE t ADD col type
	}
	b.Write(d.QuoteIdent(nil, f.Column))
	b.WriteByte(' ')
	notNull := f.NotNull && f.migratesDefault() && !strings.EqualFold(strings.Trim(f.Default, "() \t"), "null")
	typ := columnType(f, d)
	if !notNull && !f.AutoIncrement {
		typ = sqlgen.NullableType(d, typ)
	}
	b.WriteString(typ)
	if f.AutoIncrement && !sqlgen.SchemaRules(d).AutoIncrementAfterPrimaryKey {
		if auto := d.AutoIncrement(&f.dialField); auto != "" {
			b.WriteByte(' ')
			b.WriteString(auto)
		}
	}
	if f.migratesDefault() {
		if notNull {
			b.WriteString(" NOT NULL")
		}
		b.WriteString(" DEFAULT ")
		b.WriteString(defaultLiteral(f, d)) // quote string defaults, matching columnDef (the CREATE TABLE path)
		if df, ok := d.(defaultFiller); ok {
			b.WriteByte(' ')
			b.WriteString(df.FillDefaultSQL())
		}
	}
	if f.Check != "" {
		b.WriteString(" CHECK (")
		b.WriteString(f.Check)
		b.WriteByte(')')
	}
	if leads, ok := d.(interface{ AutoIncrementLeadsIndex() bool }); ok && f.AutoIncrement && leads.AutoIncrementLeadsIndex() {
		b.WriteString(", ADD INDEX (") // the column has to be the first of an index from the start
		b.Write(d.QuoteIdent(nil, f.Column))
		b.WriteByte(')')
	}
	return b.String()
}

// constraintDropper is implemented by a dialect that refuses to drop a column with a default or
// a CHECK.
type constraintDropper interface {
	// ConstrainedColumnsQuery lists the columns of table that have one.
	ConstrainedColumnsQuery(table string) string
	// DropColumnConstraintsSQL returns the statement that drops those of the column first.
	DropColumnConstraintsSQL(table, column string) string
}

func dropColumnSQL(table, col string, constrained bool, d dialect.Dialect) string {
	var b strings.Builder
	if cd, ok := d.(constraintDropper); ok && constrained {
		b.WriteString(cd.DropColumnConstraintsSQL(table, col))
		b.WriteString("; ")
	}
	b.WriteString("ALTER TABLE ")
	b.Write(d.QuoteIdent(nil, table))
	b.WriteString(" DROP COLUMN ")
	b.Write(d.QuoteIdent(nil, col))
	return b.String()
}
