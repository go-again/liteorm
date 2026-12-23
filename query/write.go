package query

import (
	"context"
	"errors"
	"fmt"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// UpdateBuilder builds a multi-row UPDATE over T's table — the WHERE-based
// counterpart to Repo.Update (which updates one row by primary key). Set the
// columns, scope it with Where/Filter, optionally correlate with another source
// via From, then Exec (rows affected) or Returning (the changed rows as []T).
type UpdateBuilder[T any] struct {
	sess         liteorm.Session
	up           sqlgen.Update
	preds        []Predicate
	requiredFeat dialect.Feature
	buildErr     error
}

// Update starts an UPDATE over T's table.
func Update[T any](sess liteorm.Session) *UpdateBuilder[T] {
	return &UpdateBuilder[T]{sess: sess, up: sqlgen.Update{Table: tableName[T]()}, buildErr: scan.ModelError[T](sess.Dialect())}
}

// Set assigns a column to a bound value.
func (u *UpdateBuilder[T]) Set(col string, val any) *UpdateBuilder[T] {
	u.up.Set = append(u.up.Set, sqlgen.SetClause{Column: col, Arg: val})
	return u
}

// SetExpr assigns a column to a raw SQL expression (which may carry "?" markers) —
// e.g. SetExpr("views", "views + 1") or, with From, SetExpr("price", "src.price").
func (u *UpdateBuilder[T]) SetExpr(col, sqlExpr string, args ...any) *UpdateBuilder[T] {
	u.up.Set = append(u.up.Set, sqlgen.SetClause{Column: col, SQL: sqlExpr, Args: args})
	return u
}

// Inc atomically increments col by `by` in the UPDATE (col = col + by) — the typed
// form of SetExpr("col", "col + 1"), with the column quoted for the dialect so the
// read-modify-write happens in the database. Dec decrements. The column is still
// validated against T at build time.
func (u *UpdateBuilder[T]) Inc(col string, by int64) *UpdateBuilder[T] {
	return u.SetExpr(col, quoteCol(u.sess.Dialect(), col)+" + ?", by)
}

// Dec atomically decrements col by `by` (col = col - by).
func (u *UpdateBuilder[T]) Dec(col string, by int64) *UpdateBuilder[T] {
	return u.SetExpr(col, quoteCol(u.sess.Dialect(), col)+" - ?", by)
}

// Where adds a raw AND-joined predicate fragment ("?" markers bound by args).
func (u *UpdateBuilder[T]) Where(frag string, args ...any) *UpdateBuilder[T] {
	u.up.Where = append(u.up.Where, sqlgen.Expr{SQL: frag, Args: args})
	return u
}

// Filter adds typed, column-validated predicates (AND-joined).
func (u *UpdateBuilder[T]) Filter(preds ...Predicate) *UpdateBuilder[T] {
	u.preds = append(u.preds, preds...)
	return u
}

// From adds a correlated `FROM <source>` (UPDATE … FROM), so SetExpr and the
// WHERE may reference the source's columns. The source is raw SQL (a table, a
// derived table, or a VALUES list) and may carry "?" markers. Gated by
// FeatUpdateFrom (Postgres / SQLite / SQL Server; MySQL uses UPDATE … JOIN and
// raises a clear build error).
func (u *UpdateBuilder[T]) From(source string, args ...any) *UpdateBuilder[T] {
	u.up.From = &sqlgen.Expr{SQL: source, Args: args}
	u.requiredFeat |= dialect.FeatUpdateFrom
	return u
}

func (u *UpdateBuilder[T]) resolved() (sqlgen.Update, error) {
	up := u.up
	if u.buildErr != nil {
		return up, u.buildErr
	}
	d := u.sess.Dialect()
	if err := gateFeatures(u.requiredFeat, d); err != nil {
		return up, err
	}
	cols := columnSet[T]()
	for _, s := range u.up.Set {
		if err := unknownCol[T](cols, s.Column); err != nil {
			return up, err
		}
	}
	where, err := renderPreds[T](u.up.Where, u.preds, cols, d)
	if err != nil {
		return up, err
	}
	up.Where = where
	if err := requireWhere[T]("UPDATE", u.up.Where, u.preds); err != nil {
		return up, err
	}
	return up, nil
}

// statement resolves the UPDATE; with returning it reads back the columns a
// SELECT of T reads.
func (u *UpdateBuilder[T]) statement(d dialect.Dialect, returning bool) (stmt, error) {
	up, err := u.resolved()
	if err != nil {
		return nil, err
	}
	if returning {
		up.Returning = scan.ReadColumns[T]()
		up.ReturningTypes = outputTypes[T](d, up.Returning)
	}
	return up, nil
}

// Exec runs the UPDATE and returns the number of rows affected.
func (u *UpdateBuilder[T]) Exec(ctx context.Context) (int64, error) {
	return execBuilt(ctx, u.sess, u)
}

// Returning runs the UPDATE and returns the changed rows as []T via RETURNING
// (Postgres/SQLite) or OUTPUT (SQL Server), reading back the columns a SELECT of
// T reads. It errors on a dialect with neither (MySQL).
func (u *UpdateBuilder[T]) Returning(ctx context.Context) ([]T, error) {
	return returningRows[T](ctx, u.sess, u)
}

// DeleteBuilder builds a multi-row DELETE over T's table — the WHERE-based
// counterpart to Repo.Delete (which deletes one row by primary key). Correlated
// deletes are expressed via Where/Filter with a subquery predicate (InQuery /
// Exists). Returning yields the deleted rows.
type DeleteBuilder[T any] struct {
	sess     liteorm.Session
	del      sqlgen.Delete
	preds    []Predicate
	buildErr error
}

// Delete starts a DELETE over T's table.
func Delete[T any](sess liteorm.Session) *DeleteBuilder[T] {
	return &DeleteBuilder[T]{sess: sess, del: sqlgen.Delete{Table: tableName[T]()}, buildErr: scan.ModelError[T](sess.Dialect())}
}

// Where adds a raw AND-joined predicate fragment ("?" markers bound by args).
func (b *DeleteBuilder[T]) Where(frag string, args ...any) *DeleteBuilder[T] {
	b.del.Where = append(b.del.Where, sqlgen.Expr{SQL: frag, Args: args})
	return b
}

// Filter adds typed, column-validated predicates (AND-joined).
func (b *DeleteBuilder[T]) Filter(preds ...Predicate) *DeleteBuilder[T] {
	b.preds = append(b.preds, preds...)
	return b
}

func (b *DeleteBuilder[T]) resolved() (sqlgen.Delete, error) {
	del := b.del
	if b.buildErr != nil {
		return del, b.buildErr
	}
	d := b.sess.Dialect()
	where, err := renderPreds[T](b.del.Where, b.preds, columnSet[T](), d)
	if err != nil {
		return del, err
	}
	del.Where = where
	if err := requireWhere[T]("DELETE", b.del.Where, b.preds); err != nil {
		return del, err
	}
	return del, nil
}

// statement resolves the DELETE; with returning it reads back the columns a
// SELECT of T reads.
func (b *DeleteBuilder[T]) statement(d dialect.Dialect, returning bool) (stmt, error) {
	del, err := b.resolved()
	if err != nil {
		return nil, err
	}
	if returning {
		del.Returning = scan.ReadColumns[T]()
		del.ReturningTypes = outputTypes[T](d, del.Returning)
	}
	return del, nil
}

// Exec runs the DELETE and returns the number of rows affected.
func (b *DeleteBuilder[T]) Exec(ctx context.Context) (int64, error) {
	return execBuilt(ctx, b.sess, b)
}

// Returning runs the DELETE and returns the deleted rows as []T via RETURNING
// (Postgres/SQLite) or OUTPUT (SQL Server), reading back the columns a SELECT of
// T reads. It errors on a dialect with neither.
func (b *DeleteBuilder[T]) Returning(ctx context.Context) ([]T, error) {
	return returningRows[T](ctx, b.sess, b)
}

// stmt is a statement model that renders for a dialect (sqlgen.Update,
// sqlgen.Delete).
type stmt interface {
	Build(d dialect.Dialect) (string, []any, error)
}

// writeBuilder is a WHERE-scoped write builder (UpdateBuilder, DeleteBuilder):
// it resolves to a statement, reading back the written rows when returning.
type writeBuilder interface {
	statement(d dialect.Dialect, returning bool) (stmt, error)
}

// execBuilt resolves and runs w, returning the number of rows affected.
func execBuilt(ctx context.Context, sess liteorm.Session, w writeBuilder) (int64, error) {
	d := sess.Dialect()
	st, err := w.statement(d, false)
	if err != nil {
		return 0, err
	}
	q, args, err := st.Build(d)
	if err != nil {
		return 0, err
	}
	return execAffected(ctx, sess, q, args)
}

// returningRows resolves w with its written rows read back, runs it, and scans
// the rows into []T. It errors on a dialect that cannot return rows from a
// write.
func returningRows[T any](ctx context.Context, sess liteorm.Session, w writeBuilder) ([]T, error) {
	d := sess.Dialect()
	if err := checkReturning(d); err != nil {
		return nil, err
	}
	st, err := w.statement(d, true)
	if err != nil {
		return nil, err
	}
	q, args, err := st.Build(d)
	if err != nil {
		return nil, err
	}
	return Raw[T](ctx, sess, q, args...)
}

// ErrUnfilteredWrite is wrapped by the error an UPDATE or DELETE builder
// returns, before running anything, when the statement would write every row:
// it has no Where or Filter, or its typed filters all match every row (an empty
// And, NOT IN of an empty list). An explicit Where("1 = 1") writes every row on
// purpose.
var ErrUnfilteredWrite = errors.New("query: unfiltered write")

// requireWhere refuses a WHERE-less UPDATE/DELETE — a guard against an accidental
// whole-table write. Typed filters that are all true for every row (an empty
// And, NOT IN of an empty list) count as no WHERE, so an empty filter list never
// writes the whole table. An explicit raw Where("1 = 1") opts in.
func requireWhere[T any](verb string, raw []sqlgen.Expr, preds []Predicate) error {
	if len(raw) > 0 {
		return nil
	}
	if len(preds) == 0 {
		return unfilteredWriteError{fmt.Errorf("query: refusing a WHERE-less %s on %q — add a Where/Filter (use Where(\"1 = 1\") to affect every row on purpose)", verb, tableName[T]())}
	}
	for _, p := range preds {
		if p.truth != truthAlways {
			return nil
		}
	}
	return unfilteredWriteError{fmt.Errorf("query: refusing a %s on %q whose filters match every row — add a Where/Filter that selects rows (use Where(\"1 = 1\") to affect every row on purpose)", verb, tableName[T]())}
}

// unfilteredWriteError is a refusal from requireWhere: it reads as its own
// message and wraps ErrUnfilteredWrite.
type unfilteredWriteError struct{ error }

func (unfilteredWriteError) Unwrap() error { return ErrUnfilteredWrite }

// outputTypes returns, on an OUTPUT dialect, the SQL type of each returned
// column for the table variable the rows are collected in. A field whose tag
// declares a column type with `type:` gets that type, so the value comes back
// exactly as a plain SELECT of the column returns it; any other field gets the
// type for the Go type of its stored value (its codec's storage type, for a
// field with a codec). It returns nil on other dialects.
func outputTypes[T any](d dialect.Dialect, cols []string) []string {
	if !d.Features().Has(dialect.FeatOutput) {
		return nil
	}
	types := make([]string, len(cols))
	for i, col := range cols {
		goType, sqlType, ok := scan.StorageType[T](col)
		switch {
		case sqlType != "":
			types[i] = sqlType
		case ok:
			types[i] = sqlgen.OutputColumnType(d, scan.GoTypeName(goType))
		default:
			types[i] = sqlgen.OutputColumnType(d, "")
		}
	}
	return types
}

// checkReturning rejects a RETURNING request on a dialect that has neither
// RETURNING nor OUTPUT (MySQL).
func checkReturning(d dialect.Dialect) error {
	if !returnsWrittenRows(d) {
		return unsupported.Mark(fmt.Errorf("query: RETURNING is not supported by the %s dialect", d.Name()))
	}
	return nil
}

// returnsWrittenRows reports whether d can return the rows a write statement
// touched, through RETURNING or OUTPUT.
func returnsWrittenRows(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatReturning) || d.Features().Has(dialect.FeatOutput)
}

// execAffected runs a write statement and returns the rows affected.
func execAffected(ctx context.Context, sess liteorm.Session, q string, args []any) (int64, error) {
	res, err := sess.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}
