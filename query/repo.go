package query

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Repo is a typed repository for CRUD over T against a liteorm.Session.
type Repo[T any] struct{ core repoCore }

// repoCore is a Repo without its type, which it knows at runtime only (see selectCore).
type repoCore struct {
	model reflect.Type
	sess  liteorm.Session
}

// NewRepo constructs a Repo[T] bound to sess (a *DB or a transaction).
func NewRepo[T any](sess liteorm.Session) *Repo[T] {
	return &Repo[T]{repoCore{reflect.TypeFor[T](), sess}}
}

// Insert inserts v, reading the generated primary key back via RETURNING (or a
// plain exec where the dialect lacks it). v is updated in place on RETURNING.
// It writes every creatable column: not the key the database assigns (a single
// integer key not tagged noauto), whatever its field holds, nor the autoincrement part of a
// composite key when it isn't set, and not a field whose
// permissions exclude creates (orm readonly, gorm -> or <-:false, update-only
// <-:update), which the database fills with its default.
func (r *Repo[T]) Insert(ctx context.Context, v *T) error {
	return r.core.insert(ctx, v)
}

func (r repoCore) insert(ctx context.Context, v any) error {
	rv, err := r.structOf("Insert", v)
	if err != nil {
		return err
	}
	ins, err := r.row(sqlgen.Insert{Table: scan.TableNameOf(r.model), Columns: scan.CreateColumnsOf(r.model)}, rv)
	if err != nil {
		return err
	}
	return capture.Insert(ctx, r.sess, ins, v)
}

// InsertMany inserts vs in bulk: the backend's BulkInserter (pgx native CopyFrom)
// when available, else chunked multi-row VALUES. It writes the columns Insert
// does; a T with none to write (only an auto-increment key) is inserted one row
// of defaults at a time. It does not read primary keys back (use Insert per row
// when you need the generated id).
//
// It is all or nothing on a *liteorm.DB: when the rows take more than one
// statement, they run in one transaction, so a failing chunk leaves none of
// the rows behind. On a transaction session the statements run in that
// transaction, and the caller decides whether to commit what went in.
func (r *Repo[T]) InsertMany(ctx context.Context, vs []T) error {
	return r.core.insertMany(ctx, reflect.ValueOf(vs))
}

func (r repoCore) insertMany(ctx context.Context, vs reflect.Value) error {
	if vs.Len() == 0 {
		return nil
	}
	scan.MustBeModel(r.model, vs.Type().Elem())
	if err := scan.ModelErrorOf(r.model, r.sess.Dialect()); err != nil {
		return err
	}
	cols := scan.CreateColumnsOf(r.model)
	table := scan.TableNameOf(r.model)
	if part := scan.GeneratedPartOf(r.model); slices.Contains(cols, part) {
		return r.insertGenerating(ctx, sqlgen.Insert{Table: table, Columns: cols}, vs, part)
	}
	if bi, ok := bulkInserter(r.sess); ok && len(cols) > 0 {
		_, err := bi.CopyFrom(ctx, table, cols, &sliceRowSource{d: r.sess.Dialect(), vs: vs, cols: cols})
		return err
	}
	return r.insertRows(ctx, sqlgen.Insert{Table: table, Columns: cols}, vs)
}

// row returns ins with the values of the struct rv for its row. A part of a composite key that
// the database generates and rv doesn't set is left out.
func (r repoCore) row(ins sqlgen.Insert, rv reflect.Value) (sqlgen.Insert, error) {
	if part := scan.GeneratedPartOf(r.model); slices.Contains(ins.Columns, part) {
		switch leaves, err := scan.LeavesGeneratedPart(r.sess.Dialect(), rv); {
		case err != nil:
			return ins, fmt.Errorf("query: %w", err)
		case leaves:
			ins = withoutKey(ins, part)
		}
	}
	row, err := scan.EncodeValuesOf(r.sess.Dialect(), rv, ins.Columns)
	ins.Rows = [][]any{row}
	return ins, err
}

// withoutKey returns ins for rows that leave the key column part to the database. An upsert
// that finds its row by that column is a plain insert, since no row has the new value.
func withoutKey(ins sqlgen.Insert, part string) sqlgen.Insert {
	ins.Columns, ins.Unset = subtract(ins.Columns, []string{part}), []string{part}
	if ins.OnConflict != nil && slices.Contains(ins.OnConflict.Columns, part) {
		ins.OnConflict = nil
	}
	return ins
}

// insertGenerating runs ins for the rows vs of a model with the key column part, which the
// database generates for the rows that don't set it: consecutive rows that do, and those
// that don't, take statements of their own. On a *liteorm.DB several run in one transaction.
func (r repoCore) insertGenerating(ctx context.Context, ins sqlgen.Insert, vs reflect.Value, part string) error {
	d := r.sess.Dialect()
	leaves := make([]bool, vs.Len())
	for i := range leaves {
		var err error
		if leaves[i], err = scan.LeavesGeneratedPart(d, vs.Index(i)); err != nil {
			return fmt.Errorf("query: row %d: %w", i, err)
		}
	}
	if bi, ok := bulkInserter(r.sess); ok && ins.OnConflict == nil && !slices.Contains(leaves, !leaves[0]) {
		cols := ins.Columns
		if leaves[0] {
			cols = withoutKey(ins, part).Columns
		}
		_, err := bi.CopyFrom(ctx, ins.Table, cols, &sliceRowSource{d: d, vs: vs, cols: cols})
		return err
	}
	insert := func(r repoCore) error {
		for start, end := 0, 0; start < len(leaves); start = end {
			for end = start; end < len(leaves) && leaves[end] == leaves[start]; end++ {
			}
			run, ins := vs.Slice(start, end), ins
			if ins.WritesAutoIncrement = !leaves[start]; leaves[start] {
				ins = withoutKey(ins, part)
				if !capture.ReturnsWrittenRows(d) { // the database reports the key of a single row
					if err := r.insertEach(ctx, ins, run); err != nil {
						return err
					}
					continue
				}
			}
			if err := r.insertRows(ctx, ins, run); err != nil {
				return err
			}
		}
		return nil
	}
	if db, ok := r.sess.(*liteorm.DB); ok && vs.Len() > 1 {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return insert(repoCore{r.model, tx}) })
	}
	return insert(r)
}

// insertEach runs ins for each of the rows vs, whose structs stay as they are.
func (r repoCore) insertEach(ctx context.Context, ins sqlgen.Insert, vs reflect.Value) error {
	for i := range vs.Len() {
		rv := reflect.New(r.model).Elem()
		rv.Set(vs.Index(i))
		row, err := scan.EncodeValuesOf(r.sess.Dialect(), rv, ins.Columns)
		if err != nil {
			return err
		}
		ins.Rows = [][]any{row}
		if err := capture.InsertValue(ctx, r.sess, ins, rv); err != nil {
			return err
		}
	}
	return nil
}

// insertRows runs ins for the rows vs in multi-row statements, each bounded to stay
// under the dialect's insert limits. On a *liteorm.DB several statements run in one
// transaction.
func (r repoCore) insertRows(ctx context.Context, ins sqlgen.Insert, vs reflect.Value) error {
	maxRows := sqlgen.RowsPerInsert(r.sess.Dialect(), 0, vs.Len(), len(ins.Columns))
	if len(ins.Columns) == 0 {
		maxRows = 1 // an INSERT of defaults writes one row
	}
	if db, ok := r.sess.(*liteorm.DB); ok && vs.Len() > maxRows {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			return insertChunks(ctx, tx, ins, vs, maxRows)
		})
	}
	return insertChunks(ctx, r.sess, ins, vs, maxRows)
}

// insertChunks runs ins for the rows vs, one multi-row statement per maxRows of
// them, in order, stopping at the first error.
func insertChunks(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, vs reflect.Value, maxRows int) error {
	for start := 0; start < vs.Len(); start += maxRows {
		end := min(start+maxRows, vs.Len())
		rows := make([][]any, 0, end-start)
		for i := start; i < end; i++ {
			row, err := scan.EncodeValuesOf(sess.Dialect(), vs.Index(i), ins.Columns)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		ins.Rows = rows
		q, args, err := ins.Build(sess.Dialect())
		if err != nil {
			return err
		}
		if _, err := sess.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

// bulkInserter extracts the backend's BulkInserter capability from a session
// (available on a *DB connection; transactions fall back to multi-row VALUES).
func bulkInserter(sess liteorm.Session) (liteorm.BulkInserter, bool) {
	if h, ok := sess.(interface{ Querier() liteorm.Querier }); ok {
		if bi, ok := h.Querier().(liteorm.BulkInserter); ok {
			return bi, true
		}
	}
	return nil, false
}

type sliceRowSource struct {
	d    dialect.Dialect
	vs   reflect.Value // a slice of the model
	cols []string
	i    int
}

func (s *sliceRowSource) Next() bool { s.i++; return s.i <= s.vs.Len() }
func (s *sliceRowSource) Values() ([]any, error) {
	return scan.EncodeValuesOf(s.d, s.vs.Index(s.i-1), s.cols)
}
func (s *sliceRowSource) Err() error { return nil }

// Upsert inserts v or, on conflict with oc.Columns, updates oc.Update. It
// inserts the columns Insert writes; the default update list is every inserted
// column that is neither a conflict column, nor a part of the primary key, nor
// excluded from updates by its field's permissions (orm readonly, gorm -> or <-:false, create-only
// <-:create). An explicit update column of a field that is not both creatable
// and updatable is an error. It returns an error, before running anything, for
// a shape that can't run: a conflict column the insert does not write, such as a
// key the database assigns, which can never conflict (tag it noauto to write it,
// or use a natural unique key); update columns with UpsertDoNothing; no columns
// left to update; on SQL Server (MERGE) no conflict columns, or an update column
// that isn't inserted; on MySQL a DoNothing with no conflict column.
//
// When T is an orm soft-delete model and oc.Columns are exactly the columns of
// one of its unique indexes, which constrain only the rows that are not
// soft-deleted, the conflict target is limited to those live rows: the upsert
// updates the live row, and a soft-deleted row with the same value is left
// alone while a new row goes in.
//
// oc.Set assigns what isn't the proposed value of a column, such as a counter that
// grows by it.
//
// After a deadlock the statement runs again as that of InsertIfAbsent does: on a
// *liteorm.DB, a few times, and not in a transaction.
func (r *Repo[T]) Upsert(ctx context.Context, v *T, oc OnConflictSpec) error {
	return r.core.upsertOne(ctx, v, oc)
}

func (r repoCore) upsertOne(ctx context.Context, v any, oc OnConflictSpec) error {
	rv, err := r.structOf("Upsert", v)
	if err != nil {
		return err
	}
	ins, err := r.upsert(oc)
	if err != nil {
		return err
	}
	if ins, err = r.row(ins, rv); err != nil {
		return err
	}
	return capture.Insert(ctx, r.sess, ins, v)
}

// InsertIfAbsent inserts v, as Insert does, unless the table has a row with the same
// values in conflictColumns, and reports whether it did. The insert is one statement: of
// several callers that insert the same row at the same time, one gets true.
//
// Callers that wait for each other can end in a deadlock, on SQL Server also when they
// insert different rows. On a *liteorm.DB the insert that the database gave up for it runs
// again, a few times. In a transaction the error is liteorm.ErrDeadlock, since the database
// has undone what came before in it: see [liteorm.TransactionRetry].
//
// conflictColumns are the columns of the primary key or of a unique index. A row that
// violates another unique constraint is a liteorm.ErrUnique, except on MySQL and MariaDB,
// whose statement can't name a constraint: there a conflict on any of them gives false.
// Without conflictColumns that is so on every backend but SQL Server, where it is an error.
//
// When the row is there, nothing is read or changed, and v keeps the key it has.
func (r *Repo[T]) InsertIfAbsent(ctx context.Context, v *T, conflictColumns ...string) (inserted bool, err error) {
	return r.core.insertIfAbsent(ctx, v, conflictColumns)
}

func (r repoCore) insertIfAbsent(ctx context.Context, v any, conflictColumns []string) (inserted bool, err error) {
	rv, err := r.structOf("InsertIfAbsent", v)
	if err != nil {
		return false, err
	}
	ins, err := r.upsert(OnConflict(conflictColumns...).DoNothing())
	if err != nil {
		return false, err
	}
	if ins, err = r.row(ins, rv); err != nil {
		return false, err
	}
	return capture.InsertValueIfAbsent(ctx, r.sess, ins, rv)
}

// UpsertMany upserts vs in bulk, each row as Upsert does, with multi-row
// statements, and with DoNothing it inserts the rows that conflict with none. It
// does not read primary keys back (use Upsert per row when you need the
// generated id). It is all or nothing on a *liteorm.DB, as InsertMany is.
//
// No two elements of vs may have the same values in the conflict columns. SQLite,
// MySQL and MariaDB treat such elements in turn, but Postgres refuses to update one
// row twice in a statement, and SQL Server to insert or update it twice, so that
// even with DoNothing a new row given twice is an error there.
func (r *Repo[T]) UpsertMany(ctx context.Context, vs []T, oc OnConflictSpec) error {
	return r.core.upsertMany(ctx, reflect.ValueOf(vs), oc)
}

func (r repoCore) upsertMany(ctx context.Context, vs reflect.Value, oc OnConflictSpec) error {
	if vs.Len() == 0 {
		return nil
	}
	scan.MustBeModel(r.model, vs.Type().Elem())
	if err := scan.ModelErrorOf(r.model, r.sess.Dialect()); err != nil {
		return err
	}
	ins, err := r.upsert(oc)
	if err != nil {
		return err
	}
	if part := scan.GeneratedPartOf(r.model); slices.Contains(ins.Columns, part) {
		return r.insertGenerating(ctx, ins, vs, part)
	}
	return r.insertRows(ctx, ins, vs)
}

// upsert returns the INSERT of the upsert oc, without its rows.
func (r repoCore) upsert(oc OnConflictSpec) (sqlgen.Insert, error) {
	cols, table := scan.CreateColumnsOf(r.model), scan.TableNameOf(r.model)
	ins := sqlgen.Insert{Table: table, Columns: cols}
	set, err := conflictSet(oc.Assignments, table, scan.FieldsOfType(r.model), scan.UpdateColumnsOf(r.model), r.sess)
	if err != nil {
		return ins, err
	}
	update := oc.Update
	if oc.Action == UpsertDoUpdate {
		updatable := scan.UpdateColumnsOf(r.model)
		if len(update) == 0 && len(set) == 0 {
			kept := slices.Concat(oc.Columns, scan.PrimaryKeysOf(r.model))
			update = slices.DeleteFunc(subtract(cols, kept), func(c string) bool { return !slices.Contains(updatable, c) })
		} else if err := checkUpsertUpdate(r.model, update, cols, updatable); err != nil {
			return ins, err
		}
		if len(update)+len(set) == 0 {
			return ins, fmt.Errorf("query: upsert into %q has no columns to update: use DoNothing to keep the row as it is, or name columns in DoUpdate", table)
		}
	}
	ins.OnConflict = &sqlgen.Conflict{
		Columns: oc.Columns, Update: update, Set: set, Action: oc.Action,
		SoftDeleteColumn: scan.LiveRowsConflictColumn(r.model, oc.Columns),
	}
	return ins, nil
}

// checkUpsertUpdate rejects an explicit upsert update column whose field's
// permissions keep it out of the insert or the update. A column T does not map,
// and the auto-increment key, are left to the dialect.
func checkUpsertUpdate(t reflect.Type, update, inserted, updatable []string) error {
	written := scan.ColumnsOf(t, true)
	for _, u := range update {
		if !slices.Contains(written, u) {
			continue
		}
		if !slices.Contains(inserted, u) || !slices.Contains(updatable, u) {
			return fmt.Errorf("query: upsert on %q cannot update column %q: its field is not both creatable and updatable", scan.TableNameOf(t), u)
		}
	}
	return nil
}

// Find returns all rows matching the typed predicates, an empty, non-nil slice when there
// is none.
func (r *Repo[T]) Find(ctx context.Context, preds ...Predicate) ([]T, error) {
	return Select[T](r.core.sess).Filter(preds...).All(ctx)
}

// Get fetches the row whose primary key equals the given key, or
// liteorm.ErrNoRows. For a composite key, pass one value per key column in
// declaration order: Get(ctx, tenantID, code).
func (r *Repo[T]) Get(ctx context.Context, keys ...any) (T, error) {
	var v T
	err := r.core.get(ctx, &v, keys)
	return v, err
}

// get is Get into the struct that dst points to.
func (r repoCore) get(ctx context.Context, dst any, keys []any) error {
	if err := scan.ModelErrorOf(r.model, r.sess.Dialect()); err != nil {
		return err
	}
	pks, err := scan.RequirePK(r.model, "Get")
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	if len(keys) != len(pks) {
		return fmt.Errorf("query: Get on %s needs %d primary-key value(s), got %d", r.model, len(pks), len(keys))
	}
	d := r.sess.Dialect()
	if keys, err = scan.KeyRowOf(d, r.model, pks, keys); err != nil {
		return err
	}
	var q selectCore
	q.start(r.sess, r.model)
	q.sel.Where = sqlgen.EqExprs(d, pks, keys)
	return q.first(ctx, dst)
}

// Update writes v's updatable columns to the row identified by its primary key:
// not a primary-key column (the key identifies the row; it is never rewritten),
// and not a field whose permissions exclude updates (orm readonly, gorm -> or
// <-:false, create-only <-:create). It returns liteorm.ErrNoRows when no row
// has v's key; rewriting a row with its current values matches it and succeeds.
func (r *Repo[T]) Update(ctx context.Context, v *T) error {
	return r.core.update(ctx, v)
}

func (r repoCore) update(ctx context.Context, v any) error {
	rv, err := r.structOf("Update", v)
	if err != nil {
		return err
	}
	pks, err := scan.RequirePK(r.model, "Update")
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	cols := slices.DeleteFunc(scan.UpdateColumnsOf(r.model), func(c string) bool { return slices.Contains(pks, c) })
	vals, err := scan.EncodeValuesOf(r.sess.Dialect(), rv, cols)
	if err != nil {
		return err
	}
	set := make([]sqlgen.SetClause, len(cols))
	for i, c := range cols {
		set[i] = sqlgen.SetClause{Column: c, Arg: vals[i]}
	}
	d := r.sess.Dialect()
	keys, err := scan.KeyRowOf(d, r.model, pks, scan.ValuesOf(rv, pks))
	if err != nil {
		return err
	}
	up := sqlgen.Update{Table: scan.TableNameOf(r.model), Set: set, Where: sqlgen.EqExprs(d, pks, keys)}
	q, args, err := up.Build(d)
	if err != nil {
		return err
	}
	return r.execOne(ctx, q, args)
}

// Delete removes the row whose primary key equals the given key (one value per
// key column for a composite key). It returns liteorm.ErrNoRows when no row has
// the key.
func (r *Repo[T]) Delete(ctx context.Context, keys ...any) error {
	return r.core.delete(ctx, keys)
}

func (r repoCore) delete(ctx context.Context, keys []any) error {
	if err := scan.ModelErrorOf(r.model, r.sess.Dialect()); err != nil {
		return err
	}
	pks, err := scan.RequirePK(r.model, "Delete")
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	if len(keys) != len(pks) {
		return fmt.Errorf("query: Delete on %s needs %d primary-key value(s), got %d", r.model, len(pks), len(keys))
	}
	d := r.sess.Dialect()
	if keys, err = scan.KeyRowOf(d, r.model, pks, keys); err != nil {
		return err
	}
	del := sqlgen.Delete{Table: scan.TableNameOf(r.model), Where: sqlgen.EqExprs(d, pks, keys)}
	q, args, err := del.Build(d)
	if err != nil {
		return err
	}
	return r.execOne(ctx, q, args)
}

// execOne runs a write addressed to one row by its primary key and returns
// liteorm.ErrNoRows when it affected none.
func (r repoCore) execOne(ctx context.Context, q string, args []any) error {
	n, err := execAffected(ctx, r.sess, q, args)
	if err != nil {
		return err
	}
	if n == 0 {
		return liteorm.ErrNoRows
	}
	return nil
}

// UpsertAction is what an upsert does with a row that conflicts with an
// existing one: UpsertDoUpdate (the zero value) or UpsertDoNothing.
type UpsertAction = sqlgen.ConflictAction

const (
	// UpsertDoUpdate overwrites the conflicting row's update columns
	// (ON CONFLICT ... DO UPDATE SET). It is the zero value.
	UpsertDoUpdate = sqlgen.ConflictDoUpdate
	// UpsertDoNothing ignores the conflicting row (ON CONFLICT ... DO NOTHING).
	UpsertDoNothing = sqlgen.ConflictDoNothing
)

// OnConflictSpec describes an upsert conflict target and what to do on a
// conflict. Build it with OnConflict and DoUpdate, Set or DoNothing. Update and
// Assignments apply to UpsertDoUpdate only: a spec with UpsertDoNothing and either of
// them is an error from Upsert.
type OnConflictSpec struct {
	Columns     []string     // the conflict-target columns, each one the insert writes
	Update      []string     // the columns to overwrite; empty for the default set, or for none when there are Assignments
	Assignments []Assignment // what else to change in the existing row; see Set
	Action      UpsertAction // what to do with a conflicting row
}

// OnConflict names the conflict-target columns. Chain DoUpdate to pick the
// columns to overwrite, Set to assign other values, or DoNothing to ignore the
// conflicting row; with none of them, every written column is updated that is neither a
// conflict column nor a part of the primary key (Repo.Upsert also skips a column its
// field's permissions keep out of updates).
func OnConflict(cols ...string) OnConflictSpec { return OnConflictSpec{Columns: cols} }

// DoUpdate sets the columns to overwrite on conflict with the values the insert
// proposes.
func (o OnConflictSpec) DoUpdate(cols ...string) OnConflictSpec {
	o.Update = cols
	return o
}

// Set adds assignments to make in the existing row on conflict, each built from a
// typed column as for UpdateBuilder.Set. Inc and Dec change the existing value, and
// Column.Proposed names the one the insert proposes in an expression:
//
//	hits := query.Col[int64]("hits")
//	query.OnConflict("day", "page").Set(hits.ToExpr("? + ?", hits, hits.Proposed()))
//
// Only the columns assigned change, with those of DoUpdate if it is chained too; a
// column that both name is an error. A column that updates don't write, by its
// field's permissions or as a key the database assigns, is an error as well, unless it
// is Unvalidated.
func (o OnConflictSpec) Set(assignments ...Assignment) OnConflictSpec {
	o.Assignments = slices.Concat(o.Assignments, assignments)
	return o
}

// DoNothing makes the upsert ignore a conflicting row — INSERT ... ON CONFLICT DO
// NOTHING, the typed form of INSERT OR IGNORE — instead of updating it. On MySQL
// it renders a no-op ON DUPLICATE KEY UPDATE; on SQL Server, a MERGE with no WHEN
// MATCHED arm. A skipped insert returns no generated key.
func (o OnConflictSpec) DoNothing() OnConflictSpec {
	o.Update, o.Assignments = nil, nil
	o.Action = UpsertDoNothing
	return o
}

// structOf returns the struct that v, a *T handed to the write verb, points to, or the
// error for a nil one.
func (r repoCore) structOf(verb string, v any) (reflect.Value, error) {
	rv := reflect.ValueOf(v)
	if rv.IsNil() {
		return rv, fmt.Errorf("query: %s: nil *%s", verb, rv.Type().Elem())
	}
	scan.MustBeModel(r.model, rv.Type().Elem())
	return rv.Elem(), nil
}

func subtract(all, remove []string) []string {
	skip := make(map[string]bool, len(remove))
	for _, r := range remove {
		skip[r] = true
	}
	out := make([]string, 0, len(all))
	for _, a := range all {
		if !skip[a] {
			out = append(out, a)
		}
	}
	return out
}
