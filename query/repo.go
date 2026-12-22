package query

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Repo is a typed repository for CRUD over T against a liteorm.Session.
type Repo[T any] struct {
	sess liteorm.Session
}

// NewRepo constructs a Repo[T] bound to sess (a *DB or a transaction).
func NewRepo[T any](sess liteorm.Session) *Repo[T] { return &Repo[T]{sess: sess} }

// Insert inserts v, reading the generated primary key back via RETURNING (or a
// plain exec where the dialect lacks it). v is updated in place on RETURNING.
// It writes every creatable column: not the auto-increment key, and not a field
// whose permissions exclude creates (orm readonly, gorm -> or <-:false,
// update-only <-:update), which the database fills with its default.
func (r *Repo[T]) Insert(ctx context.Context, v *T) error {
	if err := nilModel("Insert", v); err != nil {
		return err
	}
	cols := scan.CreateColumns[T]()
	row, err := scan.EncodeValues(v, cols)
	if err != nil {
		return err
	}
	ins := sqlgen.Insert{
		Table:   tableName[T](),
		Columns: cols,
		Rows:    [][]any{row},
	}
	return InsertCapturingPK(ctx, r.sess, ins, v)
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
	if len(vs) == 0 {
		return nil
	}
	if err := scan.ModelError[T](); err != nil {
		return err
	}
	cols := scan.CreateColumns[T]()
	table := tableName[T]()
	if bi, ok := bulkInserter(r.sess); ok && len(cols) > 0 {
		_, err := bi.CopyFrom(ctx, table, cols, &sliceRowSource[T]{vs: vs, cols: cols})
		return err
	}
	// Fallback: chunked multi-row VALUES (bounded to stay under bind-var limits).
	maxRows := sqlgen.RowsPerInsert(0, len(vs), len(cols))
	if len(cols) == 0 {
		maxRows = 1 // an INSERT of defaults writes one row
	}
	if db, ok := r.sess.(*liteorm.DB); ok && len(vs) > maxRows {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			return insertChunks(ctx, tx, table, cols, vs, maxRows)
		})
	}
	return insertChunks(ctx, r.sess, table, cols, vs, maxRows)
}

// insertChunks inserts vs into table with one multi-row INSERT per maxRows
// rows, in order, stopping at the first error.
func insertChunks[T any](ctx context.Context, sess liteorm.Session, table string, cols []string, vs []T, maxRows int) error {
	for start := 0; start < len(vs); start += maxRows {
		end := min(start+maxRows, len(vs))
		rows := make([][]any, 0, end-start)
		for i := start; i < end; i++ {
			row, err := scan.EncodeValues(&vs[i], cols)
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		ins := sqlgen.Insert{Table: table, Columns: cols, Rows: rows}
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

type sliceRowSource[T any] struct {
	vs   []T
	cols []string
	i    int
}

func (s *sliceRowSource[T]) Next() bool { s.i++; return s.i <= len(s.vs) }
func (s *sliceRowSource[T]) Values() ([]any, error) {
	return scan.EncodeValues(&s.vs[s.i-1], s.cols)
}
func (s *sliceRowSource[T]) Err() error { return nil }

// Upsert inserts v or, on conflict with oc.Columns, updates oc.Update. It
// inserts the columns Insert writes; the default update list is every inserted
// column that is neither a conflict column nor excluded from updates by its
// field's permissions (orm readonly, gorm -> or <-:false, create-only
// <-:create). An explicit update column of a field that is not both creatable
// and updatable is an error. It returns an error, before running anything, for
// a shape that can't run: update columns with UpsertDoNothing; no columns left
// to update; on SQL Server (MERGE) no conflict columns, or a conflict or update
// column that isn't inserted (such as the auto-increment primary key); on MySQL
// a DoNothing with no conflict column.
//
// When T is an orm soft-delete model and oc.Columns are exactly the columns of
// one of its unique indexes, which constrain only the rows that are not
// soft-deleted, the conflict target is limited to those live rows: the upsert
// updates the live row, and a soft-deleted row with the same value is left
// alone while a new row goes in.
func (r *Repo[T]) Upsert(ctx context.Context, v *T, oc OnConflictSpec) error {
	if err := nilModel("Upsert", v); err != nil {
		return err
	}
	cols := scan.CreateColumns[T]()
	update := oc.Update
	if oc.Action == UpsertDoUpdate {
		updatable := scan.UpdateColumns[T]()
		if len(update) == 0 {
			update = slices.DeleteFunc(subtract(cols, oc.Columns), func(c string) bool { return !slices.Contains(updatable, c) })
		} else if err := checkUpsertUpdate[T](update, cols, updatable); err != nil {
			return err
		}
		if len(update) == 0 {
			return fmt.Errorf("query: upsert has no columns to update")
		}
	}
	row, err := scan.EncodeValues(v, cols)
	if err != nil {
		return err
	}
	ins := sqlgen.Insert{
		Table:   tableName[T](),
		Columns: cols,
		Rows:    [][]any{row},
		OnConflict: &sqlgen.Conflict{
			Columns: oc.Columns, Update: update, Action: oc.Action,
			SoftDeleteColumn: scan.LiveRowsConflictColumn(reflect.TypeFor[T](), oc.Columns),
		},
	}
	return InsertCapturingPK(ctx, r.sess, ins, v)
}

// checkUpsertUpdate rejects an explicit upsert update column whose field's
// permissions keep it out of the insert or the update. A column T does not map,
// and the auto-increment key, are left to the dialect.
func checkUpsertUpdate[T any](update, inserted, updatable []string) error {
	written := scan.Columns[T](true)
	for _, u := range update {
		if !slices.Contains(written, u) {
			continue
		}
		if !slices.Contains(inserted, u) || !slices.Contains(updatable, u) {
			return fmt.Errorf("query: upsert on %q cannot update column %q: its field is not both creatable and updatable", tableName[T](), u)
		}
	}
	return nil
}

// Find returns all rows matching the typed predicates.
func (r *Repo[T]) Find(ctx context.Context, preds ...Predicate) ([]T, error) {
	return Select[T](r.sess).Filter(preds...).All(ctx)
}

// InsertCapturingPK runs an INSERT and writes the generated primary key back into
// v, using the best mechanism the dialect supports: RETURNING (Postgres/SQLite)
// or OUTPUT (SQL Server) read back via a query, else LastInsertId (MySQL/SQLite).
// An upsert that updates the conflicting row reads back that row's key. An
// insert skipped by a DO NOTHING conflict, or an upsert that leaves the row as
// it was, returns no key and leaves v's key unchanged. It is exported so the orm front-end can reuse the same capture
// logic.
func InsertCapturingPK[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, v *T) error {
	if err := nilModel("InsertCapturingPK", v); err != nil {
		return err
	}
	if err := scan.ModelError[T](); err != nil {
		return err
	}
	d := sess.Dialect()
	pk, hasPK := scan.AutoPrimaryKey[T]()
	if hasPK && returnsWrittenRows(d) {
		_, err := captureReturning[T](ctx, sess, ins, pk, func(rows liteorm.Rows, i int) error {
			if i > 0 {
				return nil
			}
			return scan.Into(rows, v)
		})
		return err
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	res, err := sess.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if hasPK && d.Features().Has(dialect.FeatLastInsertID) {
		// A statement that wrote no row (an upsert that did nothing, or set a
		// row to its current values) reports no key, as 0: v's key is then left
		// as it was.
		if li, ok := res.(liteorm.LastInsertIder); ok {
			if id, err := li.LastInsertId(); err == nil && id != 0 {
				scan.SetPrimaryKey(v, id)
			}
		}
	}
	return nil
}

// InsertManyCapturingPK runs one multi-row INSERT (ins.Rows holds the batch,
// ins.Rows[i] encoding vs[i]) and, on a dialect with RETURNING/OUTPUT, writes each
// generated primary key back into its element of vs. Without RETURNING it inserts
// the batch without reading keys back (callers that need generated keys on such
// dialects insert per row). It is exported so the orm front-end can reuse the
// capture logic for batched creates.
//
// No backend guarantees the order of RETURNING/OUTPUT rows, so keys are not
// matched by arrival order. For an integer key the returned keys are sorted
// ascending and assigned in input order; this relies on the database assigning
// auto-increment keys in row order within one statement. The statement must
// return exactly one key per row (so it cannot carry a DO NOTHING conflict
// clause); any other count is an error, reported after the statement has run.
// A non-integer generated key can only be captured for a single-row batch, and a
// larger batch is rejected before anything runs.
//
// An INSERT with no columns writes one row of defaults, so a batch of them runs
// one InsertCapturingPK per row instead.
func InsertManyCapturingPK[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, vs []*T) error {
	if i := slices.Index(vs, nil); i >= 0 {
		return fmt.Errorf("query: InsertManyCapturingPK: element %d is a nil *%T", i, *new(T))
	}
	if err := scan.ModelError[T](); err != nil {
		return err
	}
	if len(ins.Columns) == 0 && len(vs) > 1 && len(ins.Rows) == len(vs) {
		for i, v := range vs {
			one := ins
			one.Rows = ins.Rows[i : i+1]
			if err := InsertCapturingPK(ctx, sess, one, v); err != nil {
				return err
			}
		}
		return nil
	}
	d := sess.Dialect()
	pk, hasPK := scan.AutoPrimaryKey[T]()
	if hasPK && returnsWrittenRows(d) {
		intKey := integerKey[T]()
		if !intKey && len(vs) > 1 {
			return fmt.Errorf("query: cannot match %d generated %q keys of a non-integer type to the rows of one INSERT into %q; insert one row at a time", len(vs), pk, ins.Table)
		}
		var keys []int64
		n, err := captureReturning[T](ctx, sess, ins, pk, func(rows liteorm.Rows, i int) error {
			switch {
			case intKey:
				var k int64
				if err := rows.Scan(&k); err != nil {
					return err
				}
				keys = append(keys, k)
			case i == 0:
				return scan.Into(rows, vs[0])
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n != len(vs) {
			return fmt.Errorf("query: INSERT into %q returned %d generated keys for %d rows", ins.Table, n, len(vs))
		}
		slices.Sort(keys)
		for i, k := range keys {
			scan.SetPrimaryKey(vs[i], k)
		}
		return nil
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	_, err = sess.ExecContext(ctx, q, args...)
	return err
}

// captureReturning runs ins as a query that returns T's generated key column
// pk, handing each returned row and its 0-based position to scanRow. It reports
// how many rows came back; a scanRow error stops the read and is returned.
func captureReturning[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, pk string, scanRow func(rows liteorm.Rows, i int) error) (int, error) {
	d := sess.Dialect()
	setReturning[T](&ins, d, pk)
	q, args, err := ins.Build(d)
	if err != nil {
		return 0, err
	}
	rows, err := sess.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		if err := scanRow(rows, n); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// setReturning makes ins return the generated key column pk. On an OUTPUT
// dialect it also supplies the key's SQL type, derived from T's key field through
// the dialect's type mapping, for the table variable the OUTPUT rows go into.
func setReturning[T any](ins *sqlgen.Insert, d dialect.Dialect, pk string) {
	ins.Returning = []string{pk}
	ins.ReturningTypes = nil
	if d.Features().Has(dialect.FeatOutput) {
		ins.ReturningTypes = []string{d.ColumnType(&dialect.Field{Name: pk, GoType: scan.GoTypeName(keyType[T]())})}
	}
}

// keyType is the Go type of T's primary-key field.
func keyType[T any]() reflect.Type {
	v, _ := scan.PrimaryKeyValue(new(T))
	return reflect.TypeOf(v)
}

// integerKey reports whether T's primary key is an integer (or a pointer to one).
func integerKey[T any]() bool {
	t := keyType[T]()
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// Get fetches the row whose primary key equals the given key, or
// liteorm.ErrNoRows. For a composite key, pass one value per key column in
// declaration order: Get(ctx, tenantID, code).
func (r *Repo[T]) Get(ctx context.Context, keys ...any) (T, error) {
	var zero T
	if err := scan.ModelError[T](); err != nil {
		return zero, err
	}
	pks, err := scan.RequirePK[T]("Get")
	if err != nil {
		return zero, fmt.Errorf("query: %w", err)
	}
	if len(keys) != len(pks) {
		return zero, fmt.Errorf("query: Get on %T needs %d primary-key value(s), got %d", zero, len(pks), len(keys))
	}
	q := Select[T](r.sess)
	for _, e := range sqlgen.EqExprs(r.sess.Dialect(), pks, keys) {
		q = q.Where(e.SQL, e.Args...)
	}
	return q.First(ctx)
}

// Update writes v's updatable columns to the row identified by its primary key:
// not a primary-key column (the key identifies the row; it is never rewritten),
// and not a field whose permissions exclude updates (orm readonly, gorm -> or
// <-:false, create-only <-:create).
func (r *Repo[T]) Update(ctx context.Context, v *T) error {
	if err := nilModel("Update", v); err != nil {
		return err
	}
	pks, err := scan.RequirePK[T]("Update")
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	cols := slices.DeleteFunc(scan.UpdateColumns[T](), func(c string) bool { return slices.Contains(pks, c) })
	vals, err := scan.EncodeValues(v, cols)
	if err != nil {
		return err
	}
	set := make([]sqlgen.SetClause, len(cols))
	for i, c := range cols {
		set[i] = sqlgen.SetClause{Column: c, Arg: vals[i]}
	}
	d := r.sess.Dialect()
	up := sqlgen.Update{
		Table: tableName[T](),
		Set:   set,
		Where: sqlgen.EqExprs(d, pks, scan.Values(v, pks)),
	}
	q, args, err := up.Build(d)
	if err != nil {
		return err
	}
	_, err = r.sess.ExecContext(ctx, q, args...)
	return err
}

// Delete removes the row whose primary key equals the given key (one value per
// key column for a composite key).
func (r *Repo[T]) Delete(ctx context.Context, keys ...any) error {
	var zero T
	if err := scan.ModelError[T](); err != nil {
		return err
	}
	pks, err := scan.RequirePK[T]("Delete")
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	if len(keys) != len(pks) {
		return fmt.Errorf("query: Delete on %T needs %d primary-key value(s), got %d", zero, len(pks), len(keys))
	}
	d := r.sess.Dialect()
	del := sqlgen.Delete{Table: tableName[T](), Where: sqlgen.EqExprs(d, pks, keys)}
	q, args, err := del.Build(d)
	if err != nil {
		return err
	}
	_, err = r.sess.ExecContext(ctx, q, args...)
	return err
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
// conflict. Build it with OnConflict and DoUpdate or DoNothing. Update applies
// to UpsertDoUpdate only: a spec with UpsertDoNothing and update columns is an
// error from Upsert.
type OnConflictSpec struct {
	Columns []string
	Update  []string
	Action  UpsertAction
}

// OnConflict names the conflict-target columns. Chain DoUpdate to pick the
// columns to overwrite, or DoNothing to ignore the conflicting row; with neither,
// every written column that is not a conflict column is updated (Repo.Upsert
// also skips a column its field's permissions keep out of updates).
func OnConflict(cols ...string) OnConflictSpec { return OnConflictSpec{Columns: cols} }

// DoUpdate sets the columns to overwrite on conflict.
func (o OnConflictSpec) DoUpdate(cols ...string) OnConflictSpec {
	o.Update = cols
	return o
}

// DoNothing makes the upsert ignore a conflicting row — INSERT ... ON CONFLICT DO
// NOTHING, the typed form of INSERT OR IGNORE — instead of updating it. On MySQL
// it renders a no-op ON DUPLICATE KEY UPDATE; on SQL Server, a MERGE with no WHEN
// MATCHED arm. A skipped insert returns no generated key.
func (o OnConflictSpec) DoNothing() OnConflictSpec {
	o.Update = nil
	o.Action = UpsertDoNothing
	return o
}

// nilModel returns the error for a Repo write verb handed a nil *T.
func nilModel[T any](verb string, v *T) error {
	if v != nil {
		return nil
	}
	return fmt.Errorf("query: %s: nil *%T", verb, *new(T))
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
