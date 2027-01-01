package orm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// Save writes v whether or not its row exists yet. When v's primary key is
// incomplete (any key part is zero) or the model has none, it inserts v (Create).
// When every key part is set, it updates the row with that key (Update), and if
// no row has that key and an insert writes the key, it inserts v instead. An insert
// writes a key the caller assigns, and an auto-increment one with OmitZero (see
// Field). Only the hooks of the write that runs fire: Before/After Create or
// Before/After Update, each with Before/AfterSave. A set key that only the database
// assigns and that matches no row is liteorm.ErrNoRows, and so is a row that exists
// outside the view, its soft-delete scope and its conditions (see Where): Save neither
// writes it nor inserts another. A row that doesn't exist is inserted as v holds it,
// whatever the conditions. A v with a set key gets its autoupdatetime fields stamped
// whichever write runs; one with a zero key is inserted as Create does, which keeps a time
// that is set. A nil v is an error.
//
// It takes two statements, so of several callers that save one new key at the same time
// all but the first to insert can get liteorm.ErrUnique. Upsert is one statement.
func (r *Repo[T]) Save(ctx context.Context, v *T) error {
	return r.core.save(ctx, v)
}

func (r *repoCore) save(ctx context.Context, v any) error {
	rv, err := r.structOf("Save", v)
	if err != nil {
		return err
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	conds, err := r.writeConditions("Save", true)
	if err != nil {
		return err
	}
	written, err := r.createColumns(s)
	if err != nil {
		return err
	}
	if len(s.PKs) == 0 {
		return r.create(ctx, v)
	}
	cols := s.pkColumns()
	// An insert that doesn't write the auto-increment key would store v under another one.
	generated := s.PK != nil && s.PK.AutoIncrement && !slices.Contains(written, s.PK.Column)
	keys := scan.ValuesOf(rv, cols)
	if slices.ContainsFunc(keys, isZeroValue) {
		return r.create(ctx, v)
	}
	if !generated {
		// A key the insert writes may name a row that does not exist yet. Probe for it
		// by the key alone, so the hooks of only the write that runs fire and a row
		// outside the view, a soft-deleted one say, is not inserted twice.
		where, err := keyExprs(r.sess.Dialect(), s, keys)
		if err != nil {
			return err
		}
		exists, err := rowExists(ctx, r.sess, s, where)
		if err != nil {
			return err
		}
		if !exists {
			// Stamped before the insert, which would keep a time that v holds.
			setAutoTimes(r.sess.Dialect(), s, rv, sessionNow(r.sess), false)
			return r.create(ctx, v)
		}
	}
	return r.updateMatching(ctx, s, rv, conds)
}

// FirstOrCreate looks up the first row matching conds; if one exists it is loaded
// into *v and created is false. Otherwise v is inserted as-is (Create, firing
// hooks) and created is true. The lookup honors the soft-delete scope and every
// Where/Filter/Scopes and OrderBy on the Repo view, but not its Limit or Offset,
// so a row outside the view is not found and v is created. The insert writes v
// as given: a view's filters are not copied into v, so set the fields a scoped
// view filters on before calling it, or the new row may fall outside the view.
// The conds are the lookup; v supplies the new row.
func (r *Repo[T]) FirstOrCreate(ctx context.Context, v *T, conds ...query.Predicate) (created bool, err error) {
	found, err := r.core.firstInto(ctx, v, conds)
	if err != nil || found {
		return false, err
	}
	return true, r.core.create(ctx, v)
}

// FirstOrInit looks up the first row matching conds; if one exists it is loaded
// into *v and found is true. Otherwise *v is left exactly as the caller supplied
// it (its default/attribute values) and NOTHING is written — found is false. The
// lookup is FirstOrCreate's: the soft-delete scope and every Where/Filter/Scopes
// and OrderBy on the Repo view, but not its Limit or Offset. It is the
// non-persisting sibling of FirstOrCreate: use it to load-or-prepare a value,
// then decide whether to Save it yourself.
func (r *Repo[T]) FirstOrInit(ctx context.Context, v *T, conds ...query.Predicate) (found bool, err error) {
	return r.core.firstInto(ctx, v, conds)
}

// firstInto sets the struct that v points to to the first row of the Repo view (its filters
// and order, without its paging) that also matches conds, and reports whether there is one.
func (r *repoCore) firstInto(ctx context.Context, v any, conds []query.Predicate) (found bool, err error) {
	q, err := r.rowBuilder(scopeOrder)
	if err != nil {
		return false, err
	}
	got := reflect.New(r.model)
	if err := first(ctx, q.Filter(conds...), got.Interface()); err != nil {
		if errors.Is(err, liteorm.ErrNoRows) {
			err = nil
		}
		return false, err
	}
	if err := r.loadRelations(ctx, got.Elem()); err != nil {
		return false, err
	}
	rv := reflect.ValueOf(v).Elem()
	rv.Set(got.Elem())
	if err := fireAfterFind(ctx, r.event, r.sess, rv); err != nil {
		return false, err
	}
	return true, nil
}

// Upsert inserts v, or on a conflict with oc's columns updates the existing row,
// in a single INSERT ... ON CONFLICT statement (a MERGE on SQL Server), unlike
// FirstOrCreate's lookup-then-insert. It writes the same columns Create does: the
// writable fields, narrowed by Only/Omit, never a readonly field, and the
// auto-increment key only when it has OmitZero (see Field) and is set. On a conflict it
// updates oc's DoUpdate columns, or by default every written column that is neither a
// conflict column, nor a part of the primary key, nor create-only (gorm "<-:create"), nor
// an autocreatetime column, so the row keeps the time it was created; a DoUpdate column
// outside the written set, or a create-only or auto-increment one, is an error, and so is
// a conflict column the insert does not write. It fires the Create
// hook set (Before/AfterCreate and Before/AfterSave), whose Event.Columns are the written
// columns. Because it is one statement, the hooks fire the same way whether the row is
// inserted or updated. A generated key is read back where the dialect supports it. One
// that the caller assigns isn't: after a conflict on another unique column the row keeps
// its own key, unless DoUpdate or Set names the key, and v the one it holds.
//
// The row it conflicts with is found by the conflict columns alone. On a view with
// conditions, such as Where("tenant = ?", 1), it could be the row of another tenant, so
// there Upsert is an error, before any hook runs, unless oc is DoNothing, which updates no
// row. Use Save, or Create and Update, on such a view. The order, the limit and the offset
// of a view are ignored.
//
// An insert keeps an autoupdatetime field that is set, as Create does. The update of an
// existing row stores the current time in its place, so the row never gets an old time
// back; v keeps the value it holds.
//
// Narrow the update with OnConflict(cols...).DoUpdate(cols...) to preserve other columns, or
// name an autocreatetime column there to store v's time in it. Assign another value than
// the proposed one, such as a counter that grows by it, with Set: it changes only the
// columns it assigns, with those of DoUpdate, whatever Only or Omit say, so name an
// autoupdatetime column in DoUpdate to stamp it too, or assign it a time with Set.
//
// Choose the rows to update with [query.OnConflictSpec.Filter]. When the existing row
// doesn't meet its conditions, nothing is written, the After hooks don't run and Upsert
// returns liteorm.ErrNoRows, as Update does for a row outside its view. v keeps the key it
// has, and what the Before hooks and the time stamps set. A transaction stays usable after
// it. Filter doesn't make an upsert on a view with conditions possible.
//
// A hook-synced search index (see SyncHooks) gets v's embedding under the key of the row
// that was inserted or updated, also when v holds another key, as after a conflict on
// another unique column; an embedding that is a column too is indexed as the row then
// holds it. A row that DoNothing skips leaves the index as it is, though the
// After hooks run for it.
//
// Upserts at the same time can end in a deadlock. On a *liteorm.DB the statement that the
// database gave up for it runs again, a few times, and no hook runs twice. In a transaction,
// and for a model with a hook-synced search index, whose write is one, the error is
// liteorm.ErrDeadlock (see [liteorm.TransactionRetry]).
//
// A nil v is an error, and so is a relation field that Create would refuse.
func (r *Repo[T]) Upsert(ctx context.Context, v *T, oc query.OnConflictSpec) error {
	return r.core.upsertOne(ctx, v, oc)
}

func (r *repoCore) upsertOne(ctx context.Context, v any, oc query.OnConflictSpec) error {
	rv, err := r.structOf("Upsert", v)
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
	u, err := r.upsert("Upsert", s, cols, oc)
	if err != nil {
		return err
	}
	if err := r.checkRelations("Upsert", s, rv); err != nil {
		return err
	}
	return r.withSidecars(ctx, s, []reflect.Value{rv}, false, func(r *repoCore) error {
		_, err := r.insert(ctx, "Upsert", s, rv, cols, u)
		return err
	})
}

// UpsertMany upserts vs in chunks of batchSize, each row as Upsert does, with
// one multi-row statement for each chunk. With DoNothing it inserts the rows that
// conflict with none, and as with Upsert anything else is an error on a view with
// conditions. The hooks, the auto timestamps, the size of a batch and what a failure
// undoes are as with CreateMany.
//
// It doesn't read back the keys the database assigns, nor the defaults it computes:
// the rows a statement returns don't say which element each belongs to. An element
// keeps the key it has, also in its After hooks. A model with a hook-synced search
// sidecar (see SyncHooks), which needs the keys, is upserted row by row, and gets
// them. As with Upsert, the elements that are skipped leave the sidecar as it is.
//
// It takes no Filter, since it couldn't say which elements that left out: use Upsert for
// each of them, in one transaction.
//
// No two elements of vs may have the same values in the conflict columns. SQLite,
// MySQL and MariaDB treat such elements in turn, but Postgres refuses to update one
// row twice in a statement, and SQL Server to insert or update it twice, so that
// even with DoNothing a new row given twice is an error there.
func (r *Repo[T]) UpsertMany(ctx context.Context, vs []*T, batchSize int, oc query.OnConflictSpec) error {
	_, err := r.core.insertMany(ctx, "UpsertMany", vs, &oc, false, batchSize)
	return err
}

// upsert returns how an insert of the columns cols treats a conflicting row under
// oc. verb names the caller in an error.
func (r *repoCore) upsert(verb string, s *Schema, cols []string, oc query.OnConflictSpec) (upsert, error) {
	if err := r.checkUpsertView(verb, oc); err != nil {
		return upsert{}, err
	}
	conflict, err := upsertConflict(r.sess.Dialect(), verb, s, cols, oc)
	if err != nil {
		return upsert{}, err
	}
	if conflict.Set, err = capture.ConflictSet(oc.Assignments, s.Type, s.Table, r.sess); err != nil {
		return upsert{}, err
	}
	if conflict.Where, err = capture.ConflictWhere(oc, s.Type, s.Table, r.sess.Dialect()); err != nil {
		return upsert{}, err
	}
	conflict.SoftDeleteColumn = liveRowsConflictColumn(s, oc.Columns)
	return upsert{Conflict: conflict, named: len(oc.Update)+len(oc.Assignments) > 0}, nil
}

func init() {
	scan.SetLiveRowsIndexed(func(t reflect.Type, cols []string) []string {
		s, err := SchemaOfType(t)
		if err != nil {
			return nil
		}
		return liveRowsIndexed(s, cols)
	})
	scan.SetLiveRowsConflict(func(t reflect.Type, cols []string) string {
		s, err := SchemaOfType(t)
		if err != nil {
			return ""
		}
		return liveRowsConflictColumn(s, cols)
	})
}

// liveRowsConflictColumn returns s's soft-delete column when cols are exactly
// the columns, in any order, of one of its live-rows-only unique indexes, and ""
// otherwise. An upsert on those columns limits its conflict target to the live
// rows, the rows that index constrains. Beside a unique index of every row on the same
// columns it returns "" too, since a soft-deleted row conflicts there as well.
func liveRowsConflictColumn(s *Schema, cols []string) string {
	if s.SoftDelete == nil {
		return ""
	}
	col := ""
	for _, ix := range s.Indexes {
		if !ix.Unique || len(ix.Columns) != len(cols) || slices.ContainsFunc(cols, func(c string) bool {
			return !slices.ContainsFunc(ix.Columns, func(ic string) bool { return strings.EqualFold(ic, c) })
		}) {
			continue
		}
		switch {
		case ix.LiveRowsOnly:
			col = s.SoftDelete.Column
		case ix.Where == "":
			return ""
		}
	}
	return col
}

// liveRowsIndexed returns those of cols that are in a live-rows-only unique index of s.
func liveRowsIndexed(s *Schema, cols []string) (in []string) {
	if s.SoftDelete == nil {
		return nil
	}
	for _, col := range cols {
		if slices.ContainsFunc(s.Indexes, func(ix Index) bool {
			return ix.LiveRowsOnly && slices.ContainsFunc(ix.Columns, func(ic string) bool { return strings.EqualFold(ic, col) })
		}) {
			in = append(in, col)
		}
	}
	return in
}

// upsertConflict resolves oc against the written columns: a DoNothing spec
// takes no update columns or assignments, an explicit update list must be a subset
// of them naming no create-only column, and the default update list is every written
// column that is neither a conflict column, nor a part of the primary key, nor
// create-only, nor the time the row was created (autocreatetime), or none when oc has
// assignments, which are left to the caller. An auto-increment column that d refuses to
// change isn't in the default list either. verb names the caller in an error.
func upsertConflict(d dialect.Dialect, verb string, s *Schema, cols []string, oc query.OnConflictSpec) (*sqlgen.Conflict, error) {
	c := &sqlgen.Conflict{Columns: oc.Columns, Action: oc.Action}
	createOnly := createOnlyColumns(s)
	switch oc.Action {
	case query.UpsertDoUpdate:
	case query.UpsertDoNothing:
		if len(oc.Update) > 0 {
			return nil, fmt.Errorf("orm: %s on %s: DoNothing takes no update columns, got %q", verb, s.Type, oc.Update)
		}
		if len(oc.Assignments) > 0 {
			return nil, fmt.Errorf("orm: %s on %s: DoNothing takes no assignments, got %d", verb, s.Type, len(oc.Assignments))
		}
		return c, nil
	default:
		return nil, fmt.Errorf("orm: %s on %s: unknown upsert action %d", verb, s.Type, oc.Action)
	}
	if len(oc.Update) > 0 {
		for _, u := range oc.Update {
			if !slices.Contains(cols, u) {
				return nil, fmt.Errorf("orm: %s on %s: update column %q is not written (unknown, readonly, auto-increment, or excluded by Only/Omit)", verb, s.Type, u)
			}
			if slices.Contains(createOnly, u) {
				return nil, fmt.Errorf("orm: %s on %s: update column %q is written on create only", verb, s.Type, u)
			}
		}
		c.Update = oc.Update
		return c, nil
	}
	if len(oc.Assignments) > 0 {
		return c, nil
	}
	kept := slices.Concat(oc.Columns, createOnly, s.pkColumns(), scan.CreateTimeColumnsOf(s.Type))
	if d.Features().Has(dialect.FeatIdentityInsert) {
		kept = append(kept, scan.CountersOf(s.Type)...)
	}
	c.Update = filterCols(cols, func(col string) bool { return !slices.Contains(kept, col) })
	if len(c.Update) == 0 {
		return nil, fmt.Errorf("orm: %s on %s has no columns to update: use DoNothing to keep the row as it is, or name columns in DoUpdate", verb, s.Type)
	}
	return c, nil
}

// createOnlyColumns returns the columns of s an update never writes but a
// create does: the create-only ones (gorm "<-:create") and those of an auto-increment key.
func createOnlyColumns(s *Schema) []string {
	var out []string
	for _, f := range s.Fields {
		if f.Creatable && (!f.Updatable || f.AutoIncrement && f.PrimaryKey) {
			out = append(out, f.Column)
		}
	}
	return out
}

// Restore clears the soft-delete timestamp of v's row and of v, bringing a soft-deleted row
// back into the live set — the symmetric partner to Delete. It targets the row by
// primary key regardless of the delete scope (so it can reach an already-deleted
// row), fires Before/AfterUpdate, and returns liteorm.ErrNoRows if no row has the key
// and matches the conditions of the view (see Where). v's soft-delete field is then as it
// was.
// Like a soft Delete it is an UPDATE, so it stamps every autoupdatetime field and
// writes it in the same statement; the hooks' Event.Columns are the soft-delete
// column followed by those columns. It errors on a model without a soft-delete
// column, and on a nil v.
func (r *Repo[T]) Restore(ctx context.Context, v *T) error {
	return r.core.restore(ctx, v)
}

func (r *repoCore) restore(ctx context.Context, v any) error {
	rv, err := r.structOf("Restore", v)
	if err != nil {
		return err
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	if s.SoftDelete == nil {
		return fmt.Errorf("orm: Restore requires a soft-delete column on %s", s.Type)
	}
	if err := s.requirePK("Restore"); err != nil {
		return err
	}
	conds, err := r.writeConditions("Restore", true)
	if err != nil {
		return err
	}
	written := false
	if _, onDB := r.sess.(*liteorm.DB); onDB && hookSynced(s, r.sess.Dialect()) {
		undo := snapshotSoftDelete(s, rv) // the write below rolls back as a whole
		defer func() {
			if !written { // also when a hook panics
				undo()
			}
		}()
	}
	err = r.withSidecars(ctx, s, nil, false, func(r *repoCore) error { return r.restoreRow(ctx, s, rv, conds) })
	written = err == nil
	return err
}

// snapshotSoftDelete records rv's soft-delete field and returns a function that
// puts the recorded value back.
func snapshotSoftDelete(s *Schema, rv reflect.Value) func() {
	field := allocFieldByIndex(rv, s.SoftDelete.GoIndex)
	saved := reflect.New(field.Type()).Elem()
	saved.Set(field)
	return func() { field.Set(saved) }
}

// restoreRow clears the soft-delete column of v's row if that matches conds, the view's
// conditions, between the update hooks.
func (r *repoCore) restoreRow(ctx context.Context, s *Schema, rv reflect.Value, conds []sqlgen.Expr) error {
	cols := append([]string{s.SoftDelete.Column}, autoUpdateColumns(s)...)
	op := r.operation(rv, cols)
	if err := op.before(ctx, hookBeforeUpdate); err != nil {
		return err
	}
	set, err := softDeleteSet(r.sess.Dialect(), s, rv, sessionNow(r.sess), time.Time{})
	if err != nil {
		return err
	}
	d := r.sess.Dialect()
	where, err := pkWhere(d, s, rv)
	if err != nil {
		return err
	}
	up := sqlgen.Update{Table: s.Table, Set: set, Where: append(where, conds...)}
	q, args, err := up.Build(d)
	if err != nil {
		return err
	}
	res, err := r.sess.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return liteorm.ErrNoRows
	}
	setSoftDeleted(s, rv, time.Time{})
	return op.afterUpdate(ctx)
}

// UpdateOnly writes only the named columns (matched by column or Go field name) of
// v to its row, firing Before/AfterUpdate hooks — a partial update. A name that
// matches no field is an error, and so is a call without a column. It is
// Only(cols...).Update, and the named columns replace any Only scope of the
// view. An autoupdatetime column gets the current
// time only when it is named: UpdateOnly(ctx, v, "title", "updated_at"). A nil v is an error.
func (r *Repo[T]) UpdateOnly(ctx context.Context, v *T, cols ...string) error {
	return r.core.updateOnly(ctx, v, cols)
}

func (r *repoCore) updateOnly(ctx context.Context, v any, cols []string) error {
	const verb = "UpdateOnly"
	if _, err := r.structOf(verb, v); err != nil {
		return err
	}
	if len(cols) == 0 {
		return fmt.Errorf("orm: %s on %s names no column", verb, r.model)
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	if _, err := colSet(s, verb, cols); err != nil {
		return err
	}
	var named repoCore
	r.only(&named, cols)
	return named.update(ctx, verb, v)
}

// CreateMany inserts vs in chunks of batchSize, firing Before/AfterCreate
// hooks and stamping auto timestamps for every row, and reading generated primary
// keys back into each element where the dialect supports RETURNING/OUTPUT (a
// non-RETURNING dialect inserts the batch without reading keys, or defaults the
// server computes, back). Each chunk is one multi-row INSERT — far fewer round
// trips than Create per row. A batchSize <= 0 means one batch for all of vs. Either
// way a batch is capped so its statement stays within the dialect's insert limits: 900 bound values on
// SQLite, 10,000 on Postgres and MySQL, and 2,000 and at most 1,000 rows on SQL
// Server. A nil element is an error, reported before anything is written, and so is
// an element with a relation field that Create would refuse.
//
// A hook-synced search sidecar (see SyncHooks) is written row by row, by two
// statements for each element, so for such a model the number of statements
// grows with len(vs) whatever batchSize is. A trigger-synced one adds none: the
// database updates it within the INSERT.
//
// The call is all or nothing. On a *liteorm.DB, when vs takes more than one
// statement (a hook-synced search sidecar's included), every batch runs in one
// transaction: an error from a hook or from
// the database rolls back the batches already inserted, so no row of vs is
// written, and each element's generated key is reset to its value before the
// call. The hooks run per row inside that transaction, and Event.Sess is the
// transaction, so their own writes roll back with it. A single statement is
// atomic by itself; as with Create, an After hook error is returned after its
// row is written. On a transaction session the batches run in the caller's
// transaction, which decides what a failure undoes.
func (r *Repo[T]) CreateMany(ctx context.Context, vs []*T, batchSize int) error {
	_, err := r.core.insertMany(ctx, "CreateMany", vs, nil, false, batchSize)
	return err
}

// insertMany is CreateMany of models, a []*T, and with oc UpsertMany. With
// ifAbsent, for which oc is a DoNothing, it is CreateManyIfAbsent and returns how many
// rows it stored. verb names the caller in an error.
func (r *repoCore) insertMany(ctx context.Context, verb string, models any, oc *query.OnConflictSpec, ifAbsent bool, batchSize int) (stored int64, err error) {
	vs, model := structsOf(models), reflect.TypeOf(models).Elem().Elem()
	if len(vs) == 0 {
		return 0, nil
	}
	if i := indexNil(vs); i >= 0 {
		return 0, fmt.Errorf("orm: %s: element %d is a nil *%s", verb, i, model)
	}
	scan.MustBeModel(r.model, model)
	s, err := r.schema()
	if err != nil {
		return 0, err
	}
	cols, err := r.createColumns(s)
	if err != nil {
		return 0, err
	}
	var u upsert
	if oc != nil {
		if u, err = r.upsert(verb, s, cols, *oc); err != nil {
			return 0, err
		}
		if len(u.Where) > 0 {
			return 0, fmt.Errorf("orm: %s on %s takes no Filter, since it couldn't say which rows it left out: use Upsert for each row, in one transaction", verb, s.Type)
		}
		u.ifAbsent = ifAbsent
	}
	for i, v := range vs {
		if err := r.checkElement(verb, i, s, v); err != nil {
			return 0, err
		}
	}
	batchSize = sqlgen.RowsPerInsert(r.sess.Dialect(), batchSize, len(vs), len(cols))
	hooks := hooksOf(s.Type, r.sess)
	multi := len(vs) > batchSize || severalStatements(r.sess.Dialect(), s, hooks, vs, cols) ||
		len(vs) > 1 && ifAbsent && hooks.hasAfterCreate()
	err = r.withSidecars(ctx, s, vs, multi, func(r *repoCore) error {
		stored, err = r.insertBatches(ctx, verb, s, cols, vs, u, batchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	return stored, nil
}

// insertBatches inserts vs in batches of batchSize rows on r's session, updating the
// rows they conflict with when u is set, and returns how many it stored with u.ifAbsent.
func (r *repoCore) insertBatches(ctx context.Context, verb string, s *Schema, cols []string, vs []reflect.Value, u upsert, batchSize int) (stored int64, err error) {
	done := 0 // elements of the batches before this one
	for batch := range slices.Chunk(vs, batchSize) {
		rows := make([]insertValues, len(batch))
		now := sessionNow(r.sess)
		ops := make([]operation, len(batch))
		for i, v := range batch {
			ops[i] = r.operation(v, cols)
			if err := ops[i].before(ctx, hookBeforeCreate); err != nil {
				return 0, err
			}
			if err := r.checkElement(verb, done+i, s, v); err != nil {
				return 0, err
			}
			var err error
			if rows[i], err = newInsertValues(r.sess, s, v, cols, now); err != nil {
				return 0, err
			}
		}
		u, err := u.stamped(r.sess.Dialect(), s, now)
		if err != nil {
			return 0, err
		}
		writes, n, err := r.insertRows(ctx, s, batch, rows, u)
		if err != nil {
			return 0, err
		}
		stored += n

		for i := range batch {
			var row rowWrite
			if writes != nil {
				row = writes[i]
			}
			if u.ifAbsent && row.skipped {
				continue
			}
			row.columns = cols
			if err := ops[i].afterCreate(ctx, row); err != nil {
				return 0, err
			}
		}
		done += len(batch)
	}
	return stored, nil
}

// checkElement is checkRelations for element i of a call of the batch write verb. It names
// the element only for an error, because formatting that costs more than the check.
func (r *repoCore) checkElement(verb string, i int, s *Schema, v reflect.Value) error {
	err := r.checkRelations(verb, s, v)
	if err != nil {
		err = r.checkRelations(fmt.Sprintf("%s: element %d", verb, i), s, v)
	}
	return err
}

// snapshotKeys records the primary key of each element of vs that the database
// generates, an auto-increment one or one left to its default, and its other
// auto-increment fields. It returns a function
// that puts the recorded values back, undoing the ones read back from rows a
// rolled-back transaction removed, or nil when s has no such field.
func snapshotKeys(s *Schema, vs []reflect.Value) func() {
	key := s.generatedKey()
	if key == nil && s.PK != nil && s.PK.OmitZero {
		key = s.PK
	}
	generated := s.counters
	if key != nil && !slices.Contains(generated, key) {
		generated = append(slices.Clip(generated), key)
	}
	if len(generated) == 0 {
		return nil
	}
	fields := make([]reflect.Value, 0, len(vs)*len(generated))
	saved := make([]reflect.Value, 0, len(vs)*len(generated))
	for _, v := range vs {
		for _, f := range generated {
			fv, err := v.FieldByIndexErr(f.GoIndex)
			if err != nil {
				continue // it sits in a nil embedded pointer
			}
			old := reflect.New(fv.Type()).Elem()
			old.Set(fv)
			fields, saved = append(fields, fv), append(saved, old)
		}
	}
	return func() {
		for i, fv := range fields {
			fv.Set(saved[i])
		}
	}
}

func isZeroValue(v any) bool {
	rv := reflect.ValueOf(v)
	return !rv.IsValid() || rv.IsZero()
}
