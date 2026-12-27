package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// deletedScope selects which rows a read of a soft-delete model sees: live
// rows (the default), every row, or only soft-deleted rows.
type deletedScope int

const (
	scopeLive    deletedScope = iota // rows whose soft-delete column is NULL
	scopeAll                         // every row, soft-deleted or not
	scopeDeleted                     // only soft-deleted rows
)

// Repo is the declarative repository for T over a liteorm.Session: model
// writes that fire hooks and stamp auto times, and reads that honor the
// soft-delete scope. Reads run through the query front-end on the same
// session. The conditions of a view (see Where) hold for reads and for writes by key.
type Repo[T any] struct {
	_    [0]*T // keeps the Repos of two models from converting to each other
	core repoCore
}

// repoCore is a Repo without its type, which it knows at runtime only. It is compiled once
// where the methods of Repo are for each T, so all the work is done here, as in the
// builders of the query package. A view is a copy of it, and what the slices of one hold
// is never changed.
type repoCore struct {
	model      reflect.Type
	event      hookEvent // a nil *Event[T], which makes the events of the hooks
	sess       liteorm.Session
	scope      deletedScope
	onlyCols   []string    // unless nil, only these columns are written
	omitCols   []string    // these columns are never written
	readScopes []readScope // composed onto reads; their conditions onto writes by key
	preloads   []preload   // the relations that reads load with their rows
}

// view makes v, the core of a new Repo, a copy of r with change made to it, which replaces a
// slice and doesn't append to it.
//
//go:noinline
func (r *repoCore) view(v *repoCore, change func(c *repoCore)) {
	*v = *r
	change(v)
}

// builder is a SELECT of a model known at runtime only. It converts to the
// *query.SelectBuilder[T] of the model, since all of them have one underlying type.
type builder = query.SelectBuilder[struct{}]

// newSelect starts a SELECT of the model t.
func newSelect(sess liteorm.Session, t reflect.Type) *builder {
	return capture.NewSelect(sess, t).(*builder)
}

// all appends the rows of q, a query on r's model, to the slice that out points to.
func all(ctx context.Context, q *builder, out any) error {
	rows, mode, err := capture.Rows(ctx, q, reflect.TypeOf(out).Elem().Elem())
	if err != nil {
		return err
	}
	return scan.AllInto(rows, out, mode)
}

// first reads the first row of q into the struct that dst points to, or returns
// liteorm.ErrNoRows.
func first(ctx context.Context, q *builder, dst any) error {
	rows, mode, err := capture.Rows(ctx, q.Limit(1), reflect.TypeOf(dst).Elem())
	if err != nil {
		return err
	}
	found, err := scan.First(rows, dst, mode)
	if err == nil && !found {
		err = liteorm.ErrNoRows
	}
	return err
}

// NewRepo constructs a Repo[T] bound to sess (a *DB or a transaction).
//
// Its verbs take the model (Create, Update and Delete take a *T), so hooks and
// the soft-delete scope can fire. Views compose a thin filter layer
// (Where/Filter/OrderBy/Limit/Offset/Scopes) over the query builder; use
// query.Select[T] on the same Session for joins, unions, and projections.
func NewRepo[T any](sess liteorm.Session) *Repo[T] {
	return &Repo[T]{core: repoCore{model: reflect.TypeFor[T](), event: (*Event[T])(nil), sess: sess}}
}

// schema returns T's schema, or the error that makes T unusable on the Repo's
// backend or in this view.
func (r *repoCore) schema() (*Schema, error) {
	s, err := schemaOf(r.model)
	if err != nil {
		return nil, err
	}
	if r.scope == scopeDeleted && s.SoftDelete == nil {
		return nil, fmt.Errorf("orm: OnlyDeleted on %s: the model has no soft-delete column, so no row is a deleted one", r.model)
	}
	return s, s.storableOn(r.sess)
}

// IncludeDeleted returns a Repo view that includes soft-deleted rows. On a model without a
// soft-delete column it changes nothing.
func (r *Repo[T]) IncludeDeleted() *Repo[T] {
	v := new(Repo[T])
	r.core.view(&v.core, func(c *repoCore) { c.scope = scopeAll })
	return v
}

// OnlyDeleted returns a Repo view that returns only soft-deleted rows. On a model without a
// soft-delete column every call on the view is an error.
func (r *Repo[T]) OnlyDeleted() *Repo[T] {
	v := new(Repo[T])
	r.core.view(&v.core, func(c *repoCore) { c.scope = scopeDeleted })
	return v
}

// Only returns a Repo view whose writes (Create, Update, Save, Upsert,
// CreateMany) touch only the named columns. It scopes writes only:
// reads through the view still load every column, so project a read with
// query.Select[T] instead. Tokens match a column name or a Go field name; a
// token that names neither makes the write return an error, and so does a call without a
// column. An insert also
// writes the caller-assigned primary-key columns, named or not; an
// auto-increment key is generated as usual. Auto-timestamp fields are stamped
// in memory but written only when named.
func (r *Repo[T]) Only(cols ...string) *Repo[T] {
	v := new(Repo[T])
	r.core.only(&v.core, cols)
	return v
}

func (r *repoCore) only(v *repoCore, cols []string) {
	if cols == nil {
		cols = []string{}
	}
	r.view(v, func(c *repoCore) { c.onlyCols = cols })
}

// Omit returns a Repo view whose writes never touch the named columns (matched
// by column name or Go field name). Like Only, it scopes writes only: reads
// still load every column. It also takes the Go name of a relation field, which
// lets an insert go ahead although it doesn't write what the field holds (see
// Create). A token that names none of these makes the write return an error.
func (r *Repo[T]) Omit(cols ...string) *Repo[T] {
	v := new(Repo[T])
	r.core.view(&v.core, func(c *repoCore) { c.omitCols = cols })
	return v
}

// operation starts one on the model value rv that writes the columns cols.
func (r *repoCore) operation(rv reflect.Value, cols []string) operation {
	return newOperation(r.event, r.sess, rv, cols)
}

// createColumns is the schema's CreateColumns narrowed by any Only/Omit
// scope; Only keeps the writable primary-key columns. It errors on an Only
// or Omit token that names no field of T.
func (r *repoCore) createColumns(s *Schema) ([]string, error) {
	return r.scopeColumns(s, s.CreateColumns(), s.PKs)
}

// updateColumns is the schema's UpdateColumns narrowed by any Only/Omit
// scope. It errors on an Only or Omit token that names no field of T.
func (r *repoCore) updateColumns(s *Schema) ([]string, error) {
	return r.scopeColumns(s, s.UpdateColumns(), nil)
}

// withoutKeptCounters returns cols, those of an update, without the auto-increment columns
// that an update of rv leaves as they are unless Only or UpdateOnly names them (see
// scan.WithoutKeptCounters).
func (r *repoCore) withoutKeptCounters(s *Schema, rv reflect.Value, cols []string) []string {
	return scan.WithoutKeptCounters(r.sess.Dialect(), rv, cols, func(col string) bool {
		return slices.ContainsFunc(s.counters, func(f *Field) bool {
			return f.Column == col && (slices.Contains(r.onlyCols, col) || slices.Contains(r.onlyCols, f.GoName))
		})
	})
}

// scopeColumns applies any Only/Omit scope to cols; Only always keeps the
// columns of keep.
func (r *repoCore) scopeColumns(s *Schema, cols []string, keep []*Field) ([]string, error) {
	if r.onlyCols != nil {
		if len(r.onlyCols) == 0 {
			return nil, fmt.Errorf("orm: Only on %s names no column", s.Type)
		}
		sel, err := colSet(s, "Only", r.onlyCols)
		if err != nil {
			return nil, err
		}
		for _, f := range keep {
			sel[f.Column] = true
		}
		cols = filterCols(cols, func(c string) bool { return sel[c] })
	}
	if len(r.omitCols) > 0 {
		om, err := colSet(s, "Omit", r.omitCols)
		if err != nil {
			return nil, err
		}
		cols = filterCols(cols, func(c string) bool { return !om[c] })
	}
	return cols, nil
}

// colSet resolves column-name or Go-field-name tokens to a set of column names.
// A token that names no field of T is an error naming the token and verb.
func colSet(s *Schema, verb string, tokens []string) (map[string]bool, error) {
	set := make(map[string]bool, len(tokens))
	for _, tok := range tokens {
		found := false
		for _, f := range s.Fields {
			if f.Column == tok || f.GoName == tok {
				set[f.Column] = true
				found = true
				break
			}
		}
		if !found && verb == "Omit" {
			_, found = s.Relations[tok]
		}
		if !found {
			return nil, fmt.Errorf("orm: %s(%q): %s has no field or column %q", verb, tok, s.Type, tok)
		}
	}
	return set, nil
}

// structOf returns the struct that v, a *T handed to a write verb, points to, or the error
// for a nil one.
func (r *repoCore) structOf(verb string, v any) (reflect.Value, error) {
	rv := reflect.ValueOf(v)
	if rv.IsNil() {
		return rv, fmt.Errorf("orm: %s: nil *%s", verb, rv.Type().Elem())
	}
	scan.MustBeModel(r.model, rv.Type().Elem())
	return rv.Elem(), nil
}

// requirePK returns an error naming op and s's type when s has no primary key.
func (s *Schema) requirePK(op string) error {
	if len(s.PKs) == 0 {
		return fmt.Errorf("orm: %s: type %s has no primary key", op, s.Type)
	}
	return nil
}

// requireSinglePK returns an error naming op and s's type unless s has exactly
// one primary-key column.
func (s *Schema) requireSinglePK(op string) error {
	if err := s.requirePK(op); err != nil {
		return err
	}
	if len(s.PKs) > 1 {
		return fmt.Errorf("orm: %s: type %s has a composite primary key; a single-column one is required", op, s.Type)
	}
	return nil
}

// pkColumns returns the column names of s's primary key, in declaration order.
func (s *Schema) pkColumns() []string {
	cols := make([]string, len(s.PKs))
	for i, pk := range s.PKs {
		cols[i] = pk.Column
	}
	return cols
}

func filterCols(cols []string, keep func(string) bool) []string {
	out := cols[:0:0]
	for _, c := range cols {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

// sessionNow returns the current time of sess's clock (see liteorm.WithClock), or
// of the real one, in UTC, for a session that has none.
func sessionNow(sess liteorm.Session) time.Time {
	if c, ok := sess.(interface{ Now() time.Time }); ok {
		return c.Now()
	}
	return time.Now().UTC()
}

// setAutoTimes stamps the autocreatetime and autoupdatetime fields of the model value rv.
// On create both are set to now while they are zero, so a value the caller provides is
// kept; on an update every autoupdatetime field is, whatever it holds. A time field
// holds now itself, an integer field the Unix time in its unit (on create, the
// autocreatetime unit of a field that has both). A field inside a nil embedded struct
// pointer is zero: the embed is allocated so the field can be stamped. A time is one that
// the column holds (see heldBy), so that the field says what the row does.
func setAutoTimes(d dialect.Dialect, s *Schema, rv reflect.Value, now time.Time, onCreate bool) {
	for _, f := range s.Fields {
		create := onCreate && f.AutoCreate
		if !f.AutoUpdate && !create {
			continue
		}
		fv := allocFieldByIndex(rv, f.GoIndex)
		if onCreate && !isZeroStamp(fv) {
			continue
		}
		unit := f.updateUnit
		if create {
			unit = f.createUnit
		}
		setStamp(fv, heldBy(d, f, now), unit)
	}
}

// heldBy returns the last time up to t that the column of f, a field for times, holds on d,
// by the type f declares for it. It is t where f declares none, or has a codec or an
// integer, which decide themselves what is stored.
func heldBy(d dialect.Dialect, f *Field, t time.Time) time.Time {
	h, ok := d.(interface {
		HeldTime(sqlType string, t time.Time) time.Time
	})
	if !ok || f.Codec != "" || stampKindOf(f.goType) != stampTime {
		return t
	}
	return h.HeldTime(declaredType(f, d), t)
}

// allocFieldByIndex is reflect.Value.FieldByIndex that allocates each nil
// embedded struct pointer on the path, so the field can be set.
func allocFieldByIndex(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v
}

// fieldOrZero is reflect.Value.FieldByIndex that returns the zero value of a field in a nil
// embedded pointer.
func fieldOrZero(v reflect.Value, index []int) reflect.Value {
	fv, err := v.FieldByIndexErr(index)
	if err != nil {
		return reflect.Zero(v.Type().FieldByIndex(index).Type)
	}
	return fv
}

// isZeroStamp reports whether fv, a time or integer field, holds no stamp yet.
func isZeroStamp(fv reflect.Value) bool {
	if stampKindOf(fv.Type()) == stampTime {
		return scan.IsZeroTime(fv)
	}
	return fv.IsZero()
}

// setStamp sets fv, a field of a stampKindOf kind, to now: a time field to now
// itself, an integer field to now as a Unix time in unit.
func setStamp(fv reflect.Value, now time.Time, unit scan.AutoTimeUnit) {
	if stampKindOf(fv.Type()) == stampInt {
		if fv.Kind() == reflect.Pointer {
			fv.Set(reflect.New(fv.Type().Elem()))
			fv = fv.Elem()
		}
		if n := unit.Unix(now); fv.CanInt() {
			fv.SetInt(n)
		} else {
			fv.SetUint(uint64(n))
		}
		return
	}
	scan.SetTime(fv, now)
}

// autoUpdateColumns returns the columns of the autoupdatetime fields of s that updates write.
func autoUpdateColumns(s *Schema) []string {
	var out []string
	for _, f := range s.Fields {
		if f.AutoUpdate && f.Updatable {
			out = append(out, f.Column)
		}
	}
	return out
}

// softDeleteSet stamps rv's autoupdatetime fields and returns the SET clauses of
// a soft Delete or Restore at now: the soft-delete column set to deletedAt (zero for
// Restore, which stores NULL; see heldBy), then each autoupdatetime column with its stamped value.
func softDeleteSet(d dialect.Dialect, s *Schema, rv reflect.Value, now, deletedAt time.Time) ([]sqlgen.SetClause, error) {
	stamps, err := stampSet(d, s, rv, now)
	if err != nil {
		return nil, err
	}
	deleted := sqlgen.SetClause{Column: s.SoftDelete.Column, Arg: scan.MarkArgOf(d, s.Type, s.SoftDelete.Column, softDeleteArg(s.SoftDelete, deletedAt))}
	return append([]sqlgen.SetClause{deleted}, stamps...), nil
}

// stampSet stamps rv's autoupdatetime fields with now and returns the SET clauses that store
// them.
func stampSet(d dialect.Dialect, s *Schema, rv reflect.Value, now time.Time) ([]sqlgen.SetClause, error) {
	setAutoTimes(d, s, rv, now, false)
	cols := autoUpdateColumns(s)
	vals, err := scan.EncodeValuesOf(d, rv, cols)
	if err != nil {
		return nil, err
	}
	set := make([]sqlgen.SetClause, len(cols))
	for i, c := range cols {
		set[i] = sqlgen.SetClause{Column: c, Arg: vals[i]}
	}
	return set, nil
}

// softDeleteArg returns the argument that stores deletedAt in the soft-delete column f, nil
// for a zero one. A type of the model's own gets its say in how it is stored.
func softDeleteArg(f *Field, deletedAt time.Time) any {
	switch {
	case deletedAt.IsZero():
		return nil
	case slices.Contains(softDeleteTypes, f.goType):
		return deletedAt
	}
	fv := reflect.New(f.goType).Elem()
	scan.SetTime(fv, deletedAt)
	return fv.Interface()
}

// setSoftDeleted writes rv's soft-delete state in memory: deletedAt marks it
// deleted, and a zero deletedAt clears the field, marking it live.
func setSoftDeleted(s *Schema, rv reflect.Value, deletedAt time.Time) {
	fv := allocFieldByIndex(rv, s.SoftDelete.GoIndex)
	if deletedAt.IsZero() {
		fv.SetZero()
		return
	}
	scan.SetTime(fv, deletedAt)
}

func (r *repoCore) scopePredicate(s *Schema) (string, bool) {
	return softDeletePredicate(r.sess.Dialect(), s, r.scope, "")
}

// softDeletePredicate renders the predicate that applies scope to s's soft-delete
// column, qualified by alias when alias is non-empty. ok is false when s has no
// soft-delete column or scope is IncludeDeleted (nothing to filter).
func softDeletePredicate(d dialect.Dialect, s *Schema, scope deletedScope, alias string) (pred string, ok bool) {
	if s.SoftDelete == nil || scope == scopeAll {
		return "", false
	}
	var b []byte
	if alias != "" {
		b = d.QuoteIdent(b, alias)
		b = append(b, '.')
	}
	b = d.QuoteIdent(b, s.SoftDelete.Column)
	if scope == scopeDeleted {
		return string(b) + " IS NOT NULL", true
	}
	return string(b) + " IS NULL", true
}

// Create inserts v, firing Before/AfterCreate hooks; the generated PK is read
// back via RETURNING where supported. A nil v is an error.
//
// It writes v's row and no other. So that nothing is lost silently, a has-many,
// has-one or many-to-many field of v that holds something is an error, and so is a
// belongs-to field that is set while its foreign key is zero. The error comes before
// any SQL and names the field; after a Before hook that set the field, it comes
// before the INSERT. Omit(field) inserts the row without it, as does a Select. The
// rule is the same for Upsert, CreateIfAbsent, CreateMany, UpsertMany, and Save and
// FirstOrCreate when they insert. CreateWithRelations inserts the related rows too.
//
// Nor does an insert look at the conditions of the view: Create on Where("tenant = ?", 1)
// stores the tenant that v holds.
//
// Every insert stores the column's default for a zero field with OmitZero (see Field)
// and sets the field to it. A default only the server can compute is left out of the
// INSERT and read back, by the primary key where the INSERT returns no row.
//
// An insert of one row also sets the readonly fields, to what the database computed for
// their columns, where the INSERT returns the row: not on MySQL and MariaDB. A field that is
// left out of migrations too is one only with a default:, since the table may not have its
// column. CreateMany does so for a T with an auto-increment key.
//
// Every insert stamps the autocreatetime and autoupdatetime fields that are zero with
// the current time, and writes one that is set as it is.
//
// Every insert leaves an auto-increment key out, whatever the field holds, for the
// database to assign. When the key has OmitZero, as in a gorm-tagged model, that is so for a
// zero key only, and a key that is set is written as it is. A key written this way
// doesn't advance the sequence of a Postgres table, so a later generated key can
// collide with it. On SQL Server the statement sets IDENTITY_INSERT on for itself,
// which needs the ALTER permission on the table. An auto-increment column that is only a part
// of the key, or outside it, is written when it is set, and left to the database otherwise,
// which is an error on SQLite.
//
// When T has a hook-synced vector index (see SyncHooks), Create, CreateIfAbsent, Upsert, Update,
// UpdateOnly, Save, Restore, ForceDelete and a hard Delete on a *liteorm.DB run the
// hooks, the row's write and the sidecar's in one transaction, which Event.Sess
// is: a failure in any of them leaves neither written. On a transaction session
// they run in the caller's transaction.
func (r *Repo[T]) Create(ctx context.Context, v *T) error {
	return r.core.create(ctx, v)
}

func (r *repoCore) create(ctx context.Context, v any) error {
	rv, err := r.structOf("Create", v)
	if err != nil {
		return err
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	cols, err := r.createColumns(s)
	if err != nil {
		return err
	}
	if err := r.checkRelations("Create", s, rv); err != nil {
		return err
	}
	return r.withSidecars(ctx, s, []reflect.Value{rv}, false, func(r *repoCore) error {
		_, err := r.insert(ctx, "Create", s, rv, cols, upsert{})
		return err
	})
}

// insert writes v's columns cols as one row, updating the row it conflicts with
// when u is set, between the create hooks. It returns false, without the hooks after the
// write, when it skipped the row because u.ifAbsent is set.
func (r *repoCore) insert(ctx context.Context, verb string, s *Schema, rv reflect.Value, cols []string, u upsert) (stored bool, err error) {
	op := r.operation(rv, cols)
	if err := op.before(ctx, hookBeforeCreate); err != nil {
		return false, err
	}
	if err := r.checkRelations(verb, s, rv); err != nil {
		return false, err
	}
	now := sessionNow(r.sess)
	w, err := newInsertValues(r.sess, s, rv, cols, now)
	if err != nil {
		return false, err
	}
	if u, err = u.stamped(r.sess.Dialect(), s, now); err != nil {
		return false, err
	}
	row, err := insertRow(ctx, r.sess, s, rv, w, u)
	if err != nil || u.ifAbsent && row.skipped {
		return false, err
	}
	row.columns = cols
	return true, op.afterCreate(ctx, row)
}

// Get fetches the row whose primary key is key, or
// liteorm.ErrNoRows. The lookup honors the soft-delete scope
// (IncludeDeleted/OnlyDeleted) and every Where/Filter/Scopes on the Repo view, so
// a row outside the view is ErrNoRows; the view's OrderBy, Limit and Offset do
// not apply. For a composite primary key, pass one value per key column, in
// declaration order: Get(ctx, tenantID, code).
func (r *Repo[T]) Get(ctx context.Context, key ...any) (T, error) {
	var v T
	err := r.core.get(ctx, &v, key)
	return v, err
}

// get is Get into the struct that dst points to.
func (r *repoCore) get(ctx context.Context, dst any, key []any) error {
	s, err := r.schema()
	if err != nil {
		return err
	}
	if err := s.requirePK("Get"); err != nil {
		return err
	}
	if len(key) != len(s.PKs) {
		return fmt.Errorf("orm: Get on %s needs %d primary-key value(s), got %d", r.model, len(s.PKs), len(key))
	}
	q, err := r.rowBuilder(scopeFilter)
	if err != nil {
		return err
	}
	cols := s.pkColumns()
	args, err := scan.KeyRowOf(r.sess.Dialect(), s.Type, cols, key)
	if err != nil {
		return err
	}
	for i, col := range cols {
		q = q.Where("? = ?", query.Col[any](col), args[i])
	}
	if err := first(ctx, q, dst); err != nil {
		return err
	}
	return r.hydrated(ctx, dst)
}

// GetMany fetches the rows whose primary key is one of keys, in a single query
// (one per chunk of keys when there are more than one statement can bind) —
// the batch form of Get, honoring the same scopes (soft-delete scope and every
// Where/Filter/Scopes on the Repo view, but not its OrderBy, Limit or Offset). It
// requires a single-column primary key (a clear error on a composite key). Rows
// come back in no particular order, and a key with no row in the view is simply
// absent; the slice is empty, not nil, when no key has one.
func (r *Repo[T]) GetMany(ctx context.Context, keys ...any) ([]T, error) {
	out := []T{}
	if err := r.core.getMany(ctx, &out, keys); err != nil {
		return nil, err
	}
	return out, nil
}

// getMany is GetMany into the slice that out points to.
func (r *repoCore) getMany(ctx context.Context, out any, keys []any) error {
	s, err := r.schema()
	if err != nil {
		return err
	}
	if err := s.requireSinglePK("GetMany"); err != nil {
		return err
	}
	if _, err := r.preloadPlan(s); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	for chunk := range slices.Chunk(keys, inListChunk(0)) {
		q, err := r.rowBuilder(scopeFilter)
		if err != nil {
			return err
		}
		args, err := scan.KeysOf(r.sess.Dialect(), s.Type, s.PK.Column, chunk)
		if err != nil {
			return err
		}
		if err := all(ctx, q.Where(inList("?", len(chunk)), append([]any{query.Col[any](s.PK.Column)}, args...)...), out); err != nil {
			return err
		}
	}
	return r.loaded(ctx, out)
}

// pkWhere builds the WHERE expressions matching the primary key of the model value
// rv — every column of a composite key. The caller has already checked that s has a
// primary key.
func pkWhere(d dialect.Dialect, s *Schema, rv reflect.Value) ([]sqlgen.Expr, error) {
	return keyExprs(d, s, scan.ValuesOf(rv, s.pkColumns()))
}

// keyExprs builds the WHERE expressions matching the primary key keys, one value
// per key column.
func keyExprs(d dialect.Dialect, s *Schema, keys []any) ([]sqlgen.Expr, error) {
	cols := s.pkColumns()
	args, err := scan.KeyRowOf(d, s.Type, cols, keys)
	if err != nil {
		return nil, err
	}
	return sqlgen.EqExprs(d, cols, args), nil
}

// Find returns all rows matching the soft-delete scope and any read scopes
// composed via Where/Filter/OrderBy/Limit/Offset/Scopes, an empty, non-nil slice when
// there is none.
func (r *Repo[T]) Find(ctx context.Context) ([]T, error) {
	out := []T{}
	if err := r.core.find(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// find is Find into the slice that out points to.
func (r *repoCore) find(ctx context.Context, out any) error {
	q, err := r.rowBuilder(scopePage)
	if err != nil {
		return err
	}
	if err := all(ctx, q, out); err != nil {
		return err
	}
	return r.loaded(ctx, out)
}

// Update writes v's non-key columns to the row identified by its PK, firing
// Before/AfterUpdate hooks. It returns liteorm.ErrNoRows when no row of the view, its
// soft-delete scope and its conditions (see Where), has that key. When there is no column
// to write (a model made only of primary-key columns, or an Only/Omit that leaves none),
// it writes nothing and succeeds if the view has the row. A nil v is an error.
//
// An auto-increment column outside the key keeps the row's value when v doesn't set it, and
// always on SQL Server, which refuses to change one. Only and UpdateOnly write one by its name,
// whatever v holds.
//
// After liteorm.ErrNoRows, v keeps what the Before hooks set and the new time in its
// autoupdatetime fields.
func (r *Repo[T]) Update(ctx context.Context, v *T) error {
	return r.core.update(ctx, "Update", v)
}

func (r *repoCore) update(ctx context.Context, verb string, v any) error {
	rv, err := r.structOf(verb, v)
	if err != nil {
		return err
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	if err := s.requirePK(verb); err != nil {
		return err
	}
	conds, err := r.writeConditions(verb, true)
	if err != nil {
		return err
	}
	return r.updateMatching(ctx, s, rv, conds)
}

// updateMatching writes v's non-key columns to the row that has its key and matches
// conds, the view's conditions.
func (r *repoCore) updateMatching(ctx context.Context, s *Schema, rv reflect.Value, conds []sqlgen.Expr) error {
	cols, err := r.updateColumns(s)
	if err != nil {
		return err
	}
	return r.withSidecars(ctx, s, nil, false, func(r *repoCore) error {
		return r.updateRow(ctx, s, rv, cols, conds)
	})
}

// updateRow writes v's columns cols to its row if that matches conds, between the
// update hooks.
func (r *repoCore) updateRow(ctx context.Context, s *Schema, rv reflect.Value, cols []string, conds []sqlgen.Expr) error {
	written := cols
	if len(s.counters) > 0 {
		cols = r.withoutKeptCounters(s, rv, written)
	}
	op := r.operation(rv, cols)
	if err := op.before(ctx, hookBeforeUpdate); err != nil {
		return err
	}
	if len(s.counters) > 0 { // a hook may set or clear one
		if now := r.withoutKeptCounters(s, rv, written); !slices.Equal(now, cols) {
			cols = now
			op.writes(cols)
		}
	}
	setAutoTimes(r.sess.Dialect(), s, rv, sessionNow(r.sess), false)
	vals, err := scan.EncodeValuesOf(r.sess.Dialect(), rv, cols)
	if err != nil {
		return err
	}
	set := make([]sqlgen.SetClause, len(cols))
	for i, c := range cols {
		set[i] = sqlgen.SetClause{Column: c, Arg: vals[i]}
	}
	where, err := pkWhere(r.sess.Dialect(), s, rv)
	if err != nil {
		return err
	}
	if pred, ok := r.scopePredicate(s); ok { // don't update an out-of-scope (e.g. soft-deleted) row
		where = append(where, sqlgen.Expr{SQL: pred})
	}
	where = append(where, conds...)
	if len(set) == 0 {
		// Nothing to write (a model of key columns only, or an Only/Omit that
		// leaves no updatable column): the row only has to exist.
		exists, err := rowExists(ctx, r.sess, s, where)
		if err != nil {
			return err
		}
		if !exists {
			return liteorm.ErrNoRows
		}
		return op.afterUpdate(ctx)
	}
	up := sqlgen.Update{Table: s.Table, Set: set, Where: where}
	q, args, err := up.Build(r.sess.Dialect())
	if err != nil {
		return err
	}
	res, err := r.sess.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	// A keyed update that matched no row (a wrong PK, or a row outside the view) is
	// ErrNoRows, not a silent no-op.
	if res.RowsAffected() == 0 {
		return liteorm.ErrNoRows
	}
	return op.afterUpdate(ctx)
}

// rowExists reports whether a row of s's table matches where.
func rowExists(ctx context.Context, sess liteorm.Session, s *Schema, where []sqlgen.Expr) (bool, error) {
	sel := sqlgen.Select{Table: s.Table, Projection: []string{"1"}, Where: where, HasLimit: true, Limit: 1}
	q, args, err := sel.Build(sess.Dialect())
	if err != nil {
		return false, err
	}
	rows, err := sess.Query(ctx, q, args...)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		found = true
	}
	return found, rows.Err()
}

// Delete removes v: a soft delete (UPDATE deleted_at = now) when the model has a
// soft-delete column, else a hard DELETE. A soft delete also sets v's
// soft-delete field to the deletion time it wrote, before the AfterDelete hook
// runs. Always scoped by PK (no WHERE-less delete). Fires Before/AfterDelete
// hooks. A nil v is an error.
//
// It returns liteorm.ErrNoRows when no row of the view, its soft-delete scope and its
// conditions (see Where), has that key. v's soft-delete field is then as it was, and its
// autoupdatetime fields hold the new time when the delete is a soft one.
func (r *Repo[T]) Delete(ctx context.Context, v *T) error {
	return r.core.delete(ctx, "Delete", v, false)
}

// DeleteMatching deletes the rows that match the view's conditions (Where, Filter and
// Scopes) in one statement and returns how many: softly when the model has a soft-delete
// column, stamping the autoupdatetime columns as Delete does, and for good otherwise. A
// soft delete doesn't touch the rows that are deleted already.
//
// Nothing is loaded, so no hooks fire. A hook-synced search sidecar (see SyncHooks) is
// kept current: a hard delete removes the entry of each row by a statement of its own,
// in one transaction on a *liteorm.DB, and in the caller's transaction otherwise.
//
// Conditions are all it takes. A view without any, or with ones that match every row, is
// refused with query.ErrUnfilteredWrite; Where("1 = 1") deletes every row on purpose. An
// order, a limit, an offset, Only and Omit are errors, as is a Scope that adds another
// clause, such as a join. So are OnlyDeleted, and IncludeDeleted on a soft-delete model;
// query.Delete removes rows for good, whatever their state.
func (r *Repo[T]) DeleteMatching(ctx context.Context) (int64, error) {
	return r.core.deleteMatching(ctx)
}

func (r *repoCore) deleteMatching(ctx context.Context) (int64, error) {
	const verb = "DeleteMatching"
	s, err := r.schema()
	if err != nil {
		return 0, err
	}
	if r.onlyCols != nil || len(r.omitCols) > 0 {
		return 0, fmt.Errorf("orm: %s on %s takes no Only or Omit: it deletes whole rows", verb, r.model)
	}
	if s.SoftDelete != nil && r.scope != scopeLive {
		return 0, fmt.Errorf("orm: %s on %s deletes live rows softly, and the view includes deleted ones; use query.Delete to remove rows for good", verb, r.model)
	}
	where, err := r.writeConditions(verb, false)
	if err != nil {
		return 0, err
	}
	d := r.sess.Dialect()
	if pred, ok := r.scopePredicate(s); ok {
		where = append(where, sqlgen.Expr{SQL: pred})
	}
	if s.SoftDelete != nil {
		now := sessionNow(r.sess)
		set, err := softDeleteSet(d, s, reflect.New(r.model).Elem(), now, heldBy(d, s.SoftDelete, now))
		if err != nil {
			return 0, err
		}
		return execCount(ctx, r.sess, sqlgen.Update{Table: s.Table, Set: set, Where: where})
	}
	del := sqlgen.Delete{Table: s.Table, Where: where}
	if !hookSynced(s, d) {
		return execCount(ctx, r.sess, del)
	}
	del.Returning = s.pkColumns()
	var n int64
	err = atomically(ctx, r.sess, true, func(sess liteorm.Session) error {
		stmt, args, err := del.Build(d)
		if err != nil {
			return err
		}
		rows, err := sess.Query(ctx, stmt, args...)
		if err != nil {
			return err
		}
		deleted, err := scan.AllReflect(rows, r.model, scan.Mode{}) // their keys only
		if err != nil {
			return err
		}
		for i := range deleted.Len() {
			if err := syncSearchDelete(ctx, sess, s, deleted.Index(i)); err != nil {
				return err
			}
		}
		n = int64(deleted.Len())
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// execCount runs st and returns how many rows it changed.
func execCount(ctx context.Context, sess liteorm.Session, st interface {
	Build(d dialect.Dialect) (string, []any, error)
}) (int64, error) {
	q, args, err := st.Build(sess.Dialect())
	if err != nil {
		return 0, err
	}
	res, err := sess.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// ForceDelete always issues a hard DELETE, even for soft-delete models, whose row it
// deletes whether or not it is deleted softly already. The conditions of the view hold as
// for Delete. A nil v is an error.
func (r *Repo[T]) ForceDelete(ctx context.Context, v *T) error {
	return r.core.delete(ctx, "ForceDelete", v, true)
}

func (r *repoCore) delete(ctx context.Context, verb string, v any, force bool) error {
	rv, err := r.structOf(verb, v)
	if err != nil {
		return err
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	if err := s.requirePK(verb); err != nil {
		return err
	}
	conds, err := r.writeConditions(verb, true)
	if err != nil {
		return err
	}
	soft := s.SoftDelete != nil && !force
	if soft { // the sidecar entry stays: one statement
		return r.deleteRow(ctx, s, rv, conds, soft, force)
	}
	return r.withSidecars(ctx, s, nil, false, func(r *repoCore) error {
		return r.deleteRow(ctx, s, rv, conds, soft, force)
	})
}

// deleteRow deletes v's row if it matches conds, the view's conditions, softly or not,
// between the delete hooks. force ignores the view's soft-delete scope.
func (r *repoCore) deleteRow(ctx context.Context, s *Schema, rv reflect.Value, conds []sqlgen.Expr, soft, force bool) error {
	op := r.operation(rv, nil)
	if err := op.fire(ctx, hookBeforeDelete); err != nil {
		return err
	}
	d := r.sess.Dialect()
	where, err := pkWhere(d, s, rv)
	if err != nil {
		return err
	}
	if !force { // a force delete purges regardless of scope; a normal delete respects it
		if pred, ok := r.scopePredicate(s); ok {
			where = append(where, sqlgen.Expr{SQL: pred})
		}
	}
	where = append(where, conds...)

	var deletedAt time.Time
	var stmt string
	var args []any
	if soft {
		now := sessionNow(r.sess)
		deletedAt = heldBy(d, s.SoftDelete, now)
		// A soft delete is an UPDATE, so it also bumps any autoUpdateTime column.
		set, setErr := softDeleteSet(d, s, rv, now, deletedAt)
		if setErr != nil {
			return setErr
		}
		up := sqlgen.Update{Table: s.Table, Set: set, Where: where}
		stmt, args, err = up.Build(d)
	} else {
		del := sqlgen.Delete{Table: s.Table, Where: where}
		stmt, args, err = del.Build(d)
	}
	if err != nil {
		return err
	}
	res, err := r.sess.Exec(ctx, stmt, args...)
	if err != nil {
		return err
	}
	// A keyed delete that matched no row (a wrong PK, or a row outside the view, as one
	// deleted already) is ErrNoRows, not a silent no-op.
	if res.RowsAffected() == 0 {
		return liteorm.ErrNoRows
	}
	if soft {
		setSoftDeleted(s, rv, deletedAt)
	} else { // a hard delete removes the row from hook-synced sidecars too
		if err := syncSearchDelete(ctx, r.sess, s, rv); err != nil {
			return err
		}
	}
	return op.fire(ctx, hookAfterDelete)
}
