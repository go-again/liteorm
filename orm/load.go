package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// loadOpts carries the optional filters, order, and soft-delete scope applied to
// the batched children query of an eager load. It stays one query — these
// constrain the single IN-based fetch, they do not make it per-parent.
type loadOpts struct {
	where []sqlgen.Expr
	order []query.OrderTerm
	scope deletedScope // scopeLive (the zero value) or scopeAll
}

// LoadOption customizes the batched children query of Load, LoadPath,
// Preloader.With and Repo.Preload: a filter and/or an order on the related rows, or
// whether soft-deleted related rows are included. Options keep the load N+1-safe (still one
// query per relation). LoadWhere takes a raw SQL fragment with "?" placeholders (renumbered
// per dialect), as Repo.Where does, and LoadOrderBy the terms of query's OrderBy. Both name
// columns of the related table; where a path is given, that is the table of its last
// segment. A many-to-many load joins the join table, so in raw SQL qualify a column name
// that both tables have with the related table's.
type LoadOption func(*loadOpts)

// LoadWhere restricts the loaded children with a raw predicate fragment, e.g.
// LoadWhere("published_at IS NOT NULL") or LoadWhere("status = ?", "active").
func LoadWhere(frag string, args ...any) LoadOption {
	return func(o *loadOpts) { o.where = append(o.where, sqlgen.Expr{SQL: frag, Args: args, Raw: true}) }
}

// LoadOrderBy orders the loaded children, e.g. LoadOrderBy(query.Desc(CreatedAt)). A typed
// column is validated against the related model and is the one of its table, and NULLs come
// first ascending and last descending on every database (see query.OrderTerm).
// query.RawOrderTerm takes SQL as written.
func LoadOrderBy(terms ...query.OrderTerm) LoadOption {
	return func(o *loadOpts) { o.order = append(o.order, terms...) }
}

// LoadIncludeDeleted makes an eager load return soft-deleted related rows too —
// the load-side counterpart of Repo.IncludeDeleted. Without it, a related model
// with a soft-delete column contributes only its live rows. It applies to every
// relation kind (has-many, has-one, belongs-to, many-to-many) and, in LoadPath,
// to every segment of the path.
func LoadIncludeDeleted() LoadOption {
	return func(o *loadOpts) { o.scope = scopeAll }
}

func buildLoadOpts(opts []LoadOption) loadOpts {
	var lo loadOpts
	for _, o := range opts {
		o(&lo)
	}
	return lo
}

// Load eager-loads the relation `field` (has-many, has-one, belongs-to, or
// many-to-many; its target type is C) for the given parents in ONE batched query
// (SELECT ... WHERE TargetKey IN (ownerKeys...)), then assigns the results into
// each parent's field. N+1-safe by construction: the query count is 1 per Load
// call, never O(len(parents)), except that more distinct keys than one
// statement can bind (sqlgen's 900-value cap) are split into one query per
// chunk of keys. There is no lazy load — you eager-load explicitly or you don't
// have the data.
//
// Every parent's field is replaced: a parent with no matching row gets an empty,
// non-nil slice, or the zero value of a to-one field (a nil pointer), so loading
// again after rows changed drops children, or a belongs-to row, that no longer
// match. A nil slice is a relation that was not loaded. A field inside a nil
// embedded pointer gets its slice too: the embedded struct is allocated for it.
//
// When C has a soft-delete column, soft-deleted related rows are excluded unless
// LoadIncludeDeleted is passed. Owner and related keys are matched by value, not
// Go type: an int64 primary key matches a uint, int32, *uint, sql.NullInt16, or
// sql.Null[int64] foreign key, a time.Time key matches by instant whatever its
// location, a key with a codec by what the codec stores, and a nil or NULL key matches
// nothing. A number and text are never equal: when the database finds a row for such a
// pair, the load is an error.
//
// Optional LoadWhere/LoadOrderBy options filter and order the loaded children
// (still one query per chunk).
// Nested relations are loaded with LoadPath, or by chaining Load calls one level
// at a time. A belongs-to into a non-pointer struct field cannot represent "no
// matching row" (the field stays its zero value); use a pointer field if that
// distinction matters. An fk override resolves against the target type for
// has-many and the owner type for belongs-to.
//
// The AfterFind hook of C runs for each row the load reads (see AfterFindHook), and its
// error is the load's. The hooks of the parents don't run: they did when the parents were
// read.
func Load[P any, C any](ctx context.Context, sess liteorm.Session, parents []P, field string, opts ...LoadOption) error {
	if len(parents) == 0 {
		return nil
	}
	ps, err := SchemaOf[P]()
	if err != nil {
		return err
	}
	rel, ok := ps.Relations[field]
	if !ok {
		return fmt.Errorf("orm: %s has no relation %q", reflect.TypeFor[P]().Name(), field)
	}
	if rel.Target != reflect.TypeFor[C]() {
		return fmt.Errorf("orm: relation %q targets %s, not %s", field, rel.Target, reflect.TypeFor[C]())
	}
	pv := make([]reflect.Value, len(parents))
	for i := range parents {
		pv[i] = reflect.ValueOf(&parents[i]).Elem()
	}
	plan := loadNode{next: []*loadNode{{field: field, path: field, opts: buildLoadOpts(opts)}}}
	return plan.load(ctx, sess, pv)
}

// m2mQuery builds "SELECT j.<ownerFK> AS __k, <target>.<col>, … FROM <target>
// JOIN <join> AS j ON j.<targetFK> = <target>.<targetKey> WHERE j.<ownerFK> IN
// (…) [AND <soft-delete scope>] [AND <filters>] [ORDER BY …]". The target columns are
// those a read of the target fills (as Repo reads select them), qualified by the target
// table.
func m2mQuery(sess liteorm.Session, rel *Relation, cs *Schema, ownerVals []any, opts loadOpts) (string, []any, error) {
	d := sess.Dialect()
	order, err := opts.orderBy(sess, rel, cs)
	if err != nil {
		return "", nil, err
	}
	list := []string{qualified(d, joinAlias(cs), rel.OwnerFK) + " AS " + string(d.QuoteIdent(nil, m2mKeyColumn))}
	cols := scan.ReadColumnsOf(rel.Target)
	for _, c := range cols {
		list = append(list, qualified(d, cs.Table, c))
	}
	if len(cols) == 0 {
		list = append(list, string(d.QuoteIdent(nil, cs.Table))+".*")
	}
	sel := m2mSelect(d, rel, cs, ownerVals, opts)
	sel.Projection, sel.OrderBy = list, order
	return sel.Build(d)
}

// m2mSelect is the query of m2mQuery without its columns and its order.
func m2mSelect(d dialect.Dialect, rel *Relation, cs *Schema, ownerVals []any, opts loadOpts) sqlgen.Select {
	join := joinAlias(cs)
	sel := sqlgen.Select{
		Table: cs.Table,
		Joins: []sqlgen.Expr{{SQL: "JOIN " + string(d.QuoteIdent(nil, rel.JoinTable)) + " AS " + string(d.QuoteIdent(nil, join)) + " ON " + m2mOn(d, rel, cs)}},
		Where: []sqlgen.Expr{{SQL: inList(qualified(d, join, rel.OwnerFK), len(ownerVals)), Args: ownerVals}},
	}
	if pred, ok := softDeletePredicate(d, cs, opts.scope, cs.Table); ok {
		sel.Where = append(sel.Where, sqlgen.Expr{SQL: pred})
	}
	sel.Where = append(sel.Where, opts.where...)
	return sel
}

// m2mOn is the condition of the join in m2mSelect.
func m2mOn(d dialect.Dialect, rel *Relation, cs *Schema) string {
	return qualified(d, joinAlias(cs), rel.TargetFK) + " = " + qualified(d, cs.Table, rel.TargetKey)
}

// orderBy returns the ORDER BY terms of o as SQL for a load of rel, whose target is cs.
func (o loadOpts) orderBy(sess liteorm.Session, rel *Relation, cs *Schema) ([]string, error) {
	if len(o.order) == 0 {
		return nil, nil
	}
	q := newSelect(sess, cs.Type).OrderBy(o.order...)
	if rel.Kind == RelManyToMany { // next to the join table, a column needs its own table's name
		q = q.JoinAs(query.InnerJoin, joinAlias(cs), rel.JoinTable, m2mOn(sess.Dialect(), rel, cs))
	}
	return capture.OrderBy(q, cs.Type)
}

// qualified returns the quoted name of the column col of table.
func qualified(d dialect.Dialect, table, col string) string {
	return string(d.QuoteIdent(append(d.QuoteIdent(nil, table), '.'), col))
}

// joinAlias is the name of the join table in m2mSelect, which cs's table must not have.
func joinAlias(cs *Schema) string {
	if strings.EqualFold(cs.Table, "j") {
		return "j2"
	}
	return "j"
}

// m2mKeyColumn is the alias m2mQuery gives the join table's owner key.
const m2mKeyColumn = "__k"

// scanM2M scans the rows of an m2mQuery into target elements and, alongside each,
// its owner key. The key is scanned into a new value of the type of the owner's key field,
// through its codec if it has one, not an untyped destination, so it compares by value with the
// owner's field whatever Go type the driver would otherwise pick for the column
// (a Postgres uuid comes back as [16]byte, not the string the owner holds). Each
// returned key is an addressable value of that type, ready for joinKey. The
// target is read in mode.
func scanM2M(rows liteorm.Rows, owner reflect.Type, key *Field, target reflect.Type, mode scan.Mode) ([]reflect.Value, reflect.Value, error) {
	cols, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, reflect.Value{}, err
	}
	tr := &typedKeyRows{Rows: rows, idx: slices.Index(cols, m2mKeyColumn), owner: owner, key: key}
	_, items, err := scan.AllKeyedReflect(tr, m2mKeyColumn, target, mode)
	return tr.keys, items, err
}

// typedKeyRows wraps rows so the column at idx scans into a new value of the type of key, a
// field of the struct type owner; the scanned values collect in keys, one per row.
type typedKeyRows struct {
	liteorm.Rows
	idx   int
	owner reflect.Type
	key   *Field
	keys  []reflect.Value
}

func (r *typedKeyRows) Scan(dest ...any) error {
	if r.idx < 0 || r.idx >= len(dest) {
		return r.Rows.Scan(dest...)
	}
	untyped := dest[r.idx]
	key := reflect.New(r.key.goType).Elem()
	dest[r.idx] = scan.KeyDest(r.owner, r.key.Column, key)
	err := r.Rows.Scan(dest...)
	dest[r.idx] = untyped
	if err == nil {
		r.keys = append(r.keys, key)
	}
	return err
}

// linkEnds are the owner and the targets of many-to-many links, and their types. A nil one
// is an invalid Value.
type linkEnds struct {
	p, c    reflect.Type
	owner   reflect.Value
	targets []reflect.Value
}

// linkEndsOf returns those of owner, a *P, and targets, a []*C.
func linkEndsOf(owner, targets any) linkEnds {
	o := reflect.ValueOf(owner)
	return linkEnds{o.Type().Elem(), reflect.TypeOf(targets).Elem().Elem(), o.Elem(), structsOf(targets)}
}

// structsOf returns the structs that ptrs, a slice of pointers, point to, an invalid Value
// for a nil one.
func structsOf(ptrs any) []reflect.Value {
	s := reflect.ValueOf(ptrs)
	out := make([]reflect.Value, s.Len())
	for i := range out {
		out[i] = s.Index(i).Elem()
	}
	return out
}

// indexNil returns the index of the first of structs that is a nil one, or -1.
func indexNil(structs []reflect.Value) int {
	return slices.IndexFunc(structs, func(v reflect.Value) bool { return !v.IsValid() })
}

// m2mLink resolves the join-table context for a many-to-many relation of the type p to c:
// the relation, each side's key field, and the dialect.
func m2mLink(sess liteorm.Session, p, c reflect.Type, field string) (rel *Relation, ownerField, targetField *Field, d dialect.Dialect, err error) {
	ps, err := schemaOf(p)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rel, ok := ps.Relations[field]
	if !ok || rel.Kind != RelManyToMany {
		return nil, nil, nil, nil, fmt.Errorf("orm: %s has no many-to-many relation %q", p.Name(), field)
	}
	cs, err := schemaOf(c)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return rel, ps.fieldByColumn(rel.OwnerKey), cs.fieldByColumn(rel.TargetKey), sess.Dialect(), nil
}

// Attach inserts many-to-many links from owner to each target in the relation's
// join table. It is idempotent: each link is inserted with a do-nothing conflict
// clause on the (owner, target) key columns, so re-attaching an existing pair is a
// no-op that raises no error and leaves an enclosing transaction usable. The join
// table needs a primary key or unique constraint over those two columns, which
// AutoMigrate creates. Both sides must already exist: a nil or zero-key owner, or
// a nil or zero-key target (named by its position), is an error returned before
// any link is inserted. The links are inserted with multi-row statements, or with
// one statement each on SQL Server; on a *liteorm.DB several statements run in one
// transaction, so a rejected link leaves none of them. On any other session, such
// as a transaction, the enclosing transaction decides what a failure undoes.
func Attach[P any, C any](ctx context.Context, sess liteorm.Session, owner *P, field string, targets ...*C) error {
	return attach(ctx, sess, field, linkEndsOf(owner, targets))
}

func attach(ctx context.Context, sess liteorm.Session, field string, ends linkEnds) error {
	rel, okField, tkField, d, err := m2mLink(sess, ends.p, ends.c, field)
	if err != nil {
		return err
	}
	op := "Attach on " + ends.p.Name() + "." + field
	if !ends.owner.IsValid() {
		return nilOwner(op, ends.p)
	}
	if len(ends.targets) == 0 {
		return nil
	}
	ownerKey, err := linkOwnerKey(op, okField, ends.p, ends.owner)
	if err != nil {
		return err
	}
	keys, err := linkKeys(op, tkField, ends.c, ends.targets)
	if err != nil {
		return err
	}
	owners, keys, err := storedLink(d, rel, ends.p, ends.c, ownerKey, keys)
	if err != nil {
		return err
	}
	size := linksPerInsert(d, len(keys))
	return atomically(ctx, sess, len(keys) > size, func(sess liteorm.Session) error {
		for chunk := range slices.Chunk(keys, size) {
			if err := insertLinks(ctx, sess, rel, owners[0], chunk); err != nil {
				return err
			}
		}
		return nil
	})
}

// linksPerInsert is how many of total links one insertLinks call takes on d. It is one
// where the insert is a MERGE, which fails when two of its rows have a key the server
// holds equal, such as two spellings under a case-insensitive collation.
func linksPerInsert(d dialect.Dialect, total int) int {
	if d.Features().Has(dialect.FeatMerge) {
		return 1
	}
	return sqlgen.RowsPerInsert(d, 0, total, 2)
}

// insertLinks inserts the rows of the many-to-many relation rel that link the key owner
// to each of targets, except those that exist.
func insertLinks(ctx context.Context, sess liteorm.Session, rel *Relation, owner any, targets []any) error {
	cols := []string{rel.OwnerFK, rel.TargetFK}
	ins := sqlgen.Insert{
		Table:      rel.JoinTable,
		Columns:    cols,
		Rows:       make([][]any, len(targets)),
		OnConflict: &sqlgen.Conflict{Columns: cols, Action: sqlgen.ConflictDoNothing},
	}
	for i, target := range targets {
		ins.Rows[i] = []any{owner, target}
	}
	q, args, err := ins.Build(sess.Dialect())
	if err != nil {
		return err
	}
	_, err = sess.Exec(ctx, q, args...)
	return err
}

// Detach removes many-to-many links from owner to each target. Removing a link
// that does not exist is a no-op. A nil owner, or a nil target (named by its
// position), is an error returned before any link is removed. More links than one
// statement can bind are removed in one transaction on a *liteorm.DB.
func Detach[P any, C any](ctx context.Context, sess liteorm.Session, owner *P, field string, targets ...*C) error {
	return detach(ctx, sess, field, linkEndsOf(owner, targets))
}

func detach(ctx context.Context, sess liteorm.Session, field string, ends linkEnds) error {
	rel, okField, tkField, d, err := m2mLink(sess, ends.p, ends.c, field)
	if err != nil {
		return err
	}
	op := "Detach on " + ends.p.Name() + "." + field
	if !ends.owner.IsValid() {
		return nilOwner(op, ends.p)
	}
	if i := indexNil(ends.targets); i >= 0 {
		return nilTarget(op, i, ends.c)
	}
	keys := make([]any, len(ends.targets))
	for i, tgt := range ends.targets {
		keys[i] = fieldOrZero(tgt, tkField.GoIndex).Interface()
	}
	owners, keys, err := storedLink(d, rel, ends.p, ends.c, fieldOrZero(ends.owner, okField.GoIndex).Interface(), keys)
	if err != nil {
		return err
	}
	owned := sqlgen.Expr{SQL: string(d.QuoteIdent(nil, rel.OwnerFK)) + " = ?", Args: owners}
	size := inListChunk(len(owners))
	return atomically(ctx, sess, len(keys) > size, func(sess liteorm.Session) error {
		for chunk := range slices.Chunk(keys, size) {
			del := sqlgen.Delete{
				Table: rel.JoinTable,
				Where: []sqlgen.Expr{owned, {SQL: inClause(d, rel.TargetFK, len(chunk)), Args: chunk}},
			}
			q, args, err := del.Build(d)
			if err != nil {
				return err
			}
			if _, err := sess.Exec(ctx, q, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// storedLink returns the keys of a link of rel, a many-to-many relation of the type p to c,
// as its join table stores them, which is how the columns they reference do. It returns the
// owner's key as a slice of one.
func storedLink(d dialect.Dialect, rel *Relation, p, c reflect.Type, owner any, targets []any) (owners, keys []any, err error) {
	if owners, err = scan.KeysOf(d, p, rel.OwnerKey, []any{owner}); err != nil {
		return nil, nil, err
	}
	keys, err = scan.KeysOf(d, c, rel.TargetKey, targets)
	return owners, keys, err
}

func (s *Schema) fieldByColumn(col string) *Field {
	for _, f := range s.Fields {
		if f.Column == col {
			return f
		}
	}
	return nil
}

// notNullColumn reports whether the model makes the column col NOT NULL.
func (s *Schema) notNullColumn(col string) bool {
	f := s.fieldByColumn(col)
	return f != nil && (f.NotNull || f.PrimaryKey)
}

// inListChunk is how many values one IN list may bind in a statement that binds
// extra other arguments, so the statement stays within sqlgen.MaxBindArgs. A
// keyed read or write over more values runs one statement per chunk.
func inListChunk(extra int) int {
	return max(1, sqlgen.MaxBindArgs-extra)
}

// chunk is how many keys one query of a load with o on d may bind next to extra other
// arguments: what inListChunk allows, a list in a filter counted as one argument, or fewer
// where d takes no statement with that many and the elements of the lists.
func (o loadOpts) chunk(d dialect.Dialect, extra int) int {
	n, lists := extra, extra
	for _, w := range o.where {
		n += len(w.Args)
		_, args := sqlgen.ExpandLists(d, w.SQL, w.Args)
		lists += len(args)
	}
	return max(1, min(inListChunk(n), sqlgen.StatementArgs(d)-lists))
}

func inClause(d dialect.Dialect, col string, n int) string {
	return inList(string(d.QuoteIdent(nil, col)), n)
}

// inList renders "lhs IN (?, …)" with n placeholders.
func inList(lhs string, n int) string {
	var b strings.Builder
	b.WriteString(lhs)
	b.WriteString(" IN (")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('?')
	}
	b.WriteByte(')')
	return b.String()
}
