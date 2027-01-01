package query

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// UpdateBuilder builds a multi-row UPDATE over T's table — the WHERE-based
// counterpart to Repo.Update (which updates one row by primary key). Set the
// columns, scope it with Where/Filter, optionally correlate with another source
// via From, then Exec (rows affected), Returning (the changed rows as []T) or
// ReturningChanges (each changed row before and after).
//
// It writes the columns you Set and no other: no autoupdatetime column is stamped.
type UpdateBuilder[T any] struct{ core updateCore }

// updateCore is an UpdateBuilder without its row type (see selectCore).
type updateCore struct {
	model        reflect.Type
	sess         liteorm.Session
	up           sqlgen.Update
	set          []Assignment
	preds        []Predicate
	requiredFeat dialect.Feature
	buildErr     error
}

// Update starts an UPDATE over T's table.
func Update[T any](sess liteorm.Session) *UpdateBuilder[T] {
	t := reflect.TypeFor[T]()
	return &UpdateBuilder[T]{updateCore{model: t, sess: sess, up: sqlgen.Update{Table: scan.TableNameOf(t)}, buildErr: scan.ModelErrorOf(t, sess.Dialect())}}
}

// Table writes the rows of another table than T's, one with the same columns: an archive, a
// partition or a copy, whose name is only known at run time.
//
//	query.Update[Event](sess).Table("events_2024").Set(sent.To(true)).Filter(id.In(ids...))
//
// The name is quoted as a whole, as that of a TableName method is. The conditions, the types
// and the codecs are those of T, and a statement without conditions is refused as ever. A
// typed column qualified with T's own table is one of the other table then, also in ToRaw
// and in a subquery of a condition, by the rule of SelectBuilder.From. SQL text is sent as it
// is written.
func (u *UpdateBuilder[T]) Table(name string) *UpdateBuilder[T] {
	u.core.up.Table, u.core.buildErr = writeTable(name, u.core.buildErr)
	return u
}

// writeTable returns the table an UPDATE or DELETE is told to write, and its build error so
// far.
func writeTable(name string, buildErr error) (string, error) {
	if name == "" && buildErr == nil {
		buildErr = errors.New("query: Table needs the name of the table to write")
	}
	return name, buildErr
}

// Set adds column assignments, each built from a typed column:
//
//	Set(query.Col[bool]("active").To(false), query.Col[int64]("version").Inc(1))
//
// See Assignment for the forms. A column that updates don't write is a build error: a
// primary key, and a field whose permissions exclude updates (orm readonly, gorm -> or
// <-:false, create-only <-:create). To write one on purpose, such as a natural key that
// changed, name it Unvalidated, whose value is then bound as it is, without its field's
// codec:
//
//	Set(query.Col[string]("code").Unvalidated().To("new"))
func (u *UpdateBuilder[T]) Set(assignments ...Assignment) *UpdateBuilder[T] {
	appendAll(&u.core.set, assignments)
	return u
}

// Where adds a raw AND-joined predicate fragment ("?" markers bound by args). A column
// among args is written into it as its name, as in SelectBuilder.Where.
func (u *UpdateBuilder[T]) Where(frag string, args ...any) *UpdateBuilder[T] {
	appendRaw(&u.core.up.Where, frag, args)
	return u
}

// Filter adds typed, column-validated predicates (AND-joined).
func (u *UpdateBuilder[T]) Filter(preds ...Predicate) *UpdateBuilder[T] {
	appendAll(&u.core.preds, preds)
	return u
}

// From adds a correlated `FROM <source>` (UPDATE … FROM), so ToRaw and the
// WHERE may reference the source's columns. The source is raw SQL (a table, a
// derived table, or a VALUES list) and may carry "?" markers. Gated by
// FeatUpdateFrom (Postgres / SQLite / SQL Server; MySQL uses UPDATE … JOIN and
// raises a clear build error).
//
// To read other rows of the table that is written, name it in a subquery,
// "(SELECT * FROM people) AS other": SQL Server would take "people AS other" for the
// rows to write, so that is a build error there.
func (u *UpdateBuilder[T]) From(source string, args ...any) *UpdateBuilder[T] {
	u.core.from(source, args)
	return u
}

func (u *updateCore) from(source string, args []any) {
	u.up.From = &sqlgen.Expr{SQL: source, Args: args, Raw: true}
	u.requiredFeat |= dialect.FeatUpdateFrom
}

func (u *updateCore) resolved() (sqlgen.Update, error) {
	up := u.up
	if u.buildErr != nil {
		return up, u.buildErr
	}
	d := u.sess.Dialect()
	if err := gateFeatures(u.requiredFeat, d); err != nil {
		return up, err
	}
	fields := scan.FieldsOfType(u.model)
	on := writing(d, scan.TableNameOf(u.model), up.Table, up.From, u.preds)
	if up.From != nil {
		on = beside(on, up.Table)
	}
	up.Set = make([]sqlgen.SetClause, len(u.set))
	for i := range u.set {
		var err error
		if up.Set[i], err = clause(u.set[i].followed(on), up.Table, fields, u.sess); err != nil {
			return up, err
		}
		if err := checkUpdatable(u.set[i].col, up.Table, fields); err != nil {
			return up, err
		}
	}
	where, err := renderPreds(u.model, u.up.Where, u.preds, up.Table, fields, on)
	if err != nil {
		return up, err
	}
	up.Where = where
	if err := requireWhere(up.Table, "UPDATE", where[:len(u.up.Where)], u.preds, d); err != nil {
		return up, err
	}
	return up, nil
}

// checkUpdatable rejects an assignment of an UPDATE of table to col when updates don't
// write its field: a primary key, or one its permissions keep out. An unvalidated column
// is the caller's to judge.
func checkUpdatable(col colRef, table string, fields scan.Fields) error {
	f, ok := fields.Of(col.name)
	if !ok || col.unvalidated {
		return nil
	}
	why := ""
	switch {
	case f.IsKey():
		why = "it is a primary key"
	case !f.Updatable():
		why = "its field is not updatable"
	default:
		return nil
	}
	return fmt.Errorf("query: an update of %q cannot assign column %q: %s (name it Unvalidated to assign it anyway)", table, col.name, why)
}

// statement resolves the UPDATE; with returning it reads back the columns a
// SELECT of T reads.
func (u *updateCore) statement(d dialect.Dialect, returning bool) (stmt, error) {
	up, err := u.resolved()
	if err != nil {
		return nil, err
	}
	if returning {
		up.Returning = scan.ReadColumnsOf(u.model)
		up.ReturningTypes = outputTypes(d, u.model, up.Returning)
	}
	return up, nil
}

// Exec runs the UPDATE and returns the number of rows affected.
func (u *UpdateBuilder[T]) Exec(ctx context.Context) (int64, error) {
	return execBuilt(ctx, u.core.sess, &u.core)
}

// Returning runs the UPDATE and returns the changed rows as []T via RETURNING
// (Postgres/SQLite) or OUTPUT (SQL Server), reading back the columns a SELECT of
// T reads, an empty, non-nil slice when it changed none. It errors on a dialect with
// neither (MySQL).
func (u *UpdateBuilder[T]) Returning(ctx context.Context) ([]T, error) {
	return returningRows[T](ctx, u.core.model, u.core.sess, &u.core)
}

// DeleteBuilder builds a multi-row DELETE over T's table — the WHERE-based
// counterpart to Repo.Delete (which deletes one row by primary key). Correlated
// deletes are expressed via Where/Filter with a subquery predicate (InSubquery /
// Exists). Returning yields the deleted rows.
type DeleteBuilder[T any] struct{ core deleteCore }

// deleteCore is a DeleteBuilder without its row type (see selectCore).
type deleteCore struct {
	model    reflect.Type
	sess     liteorm.Session
	del      sqlgen.Delete
	preds    []Predicate
	buildErr error
}

// Delete starts a DELETE over T's table. The rows it matches are gone for good, also
// those of a model with a soft-delete column: orm's Repo.DeleteMatching marks them as
// deleted instead.
func Delete[T any](sess liteorm.Session) *DeleteBuilder[T] {
	t := reflect.TypeFor[T]()
	return &DeleteBuilder[T]{deleteCore{model: t, sess: sess, del: sqlgen.Delete{Table: scan.TableNameOf(t)}, buildErr: scan.ModelErrorOf(t, sess.Dialect())}}
}

// Table deletes from another table than T's, one with the same columns, as
// UpdateBuilder.Table does.
func (b *DeleteBuilder[T]) Table(name string) *DeleteBuilder[T] {
	b.core.del.Table, b.core.buildErr = writeTable(name, b.core.buildErr)
	return b
}

// Where adds a raw AND-joined predicate fragment ("?" markers bound by args). A column
// among args is written into it as its name, as in SelectBuilder.Where.
func (b *DeleteBuilder[T]) Where(frag string, args ...any) *DeleteBuilder[T] {
	appendRaw(&b.core.del.Where, frag, args)
	return b
}

// Filter adds typed, column-validated predicates (AND-joined).
func (b *DeleteBuilder[T]) Filter(preds ...Predicate) *DeleteBuilder[T] {
	appendAll(&b.core.preds, preds)
	return b
}

func (b *deleteCore) resolved() (sqlgen.Delete, error) {
	del := b.del
	if b.buildErr != nil {
		return del, b.buildErr
	}
	d := b.sess.Dialect()
	where, err := renderPreds(b.model, b.del.Where, b.preds, b.del.Table, scan.FieldsOfType(b.model), writing(d, scan.TableNameOf(b.model), b.del.Table, nil, b.preds))
	if err != nil {
		return del, err
	}
	del.Where = where
	if err := requireWhere(del.Table, "DELETE", where[:len(b.del.Where)], b.preds, d); err != nil {
		return del, err
	}
	return del, nil
}

// statement resolves the DELETE; with returning it reads back the columns a
// SELECT of T reads.
func (b *deleteCore) statement(d dialect.Dialect, returning bool) (stmt, error) {
	del, err := b.resolved()
	if err != nil {
		return nil, err
	}
	if returning {
		del.Returning = scan.ReadColumnsOf(b.model)
		del.ReturningTypes = outputTypes(d, b.model, del.Returning)
	}
	return del, nil
}

// Exec runs the DELETE and returns the number of rows affected.
func (b *DeleteBuilder[T]) Exec(ctx context.Context) (int64, error) {
	return execBuilt(ctx, b.core.sess, &b.core)
}

// Returning runs the DELETE and returns the deleted rows as []T via RETURNING
// (Postgres/SQLite) or OUTPUT (SQL Server), reading back the columns a SELECT of
// T reads, an empty, non-nil slice when it deleted none. It errors on a dialect with
// neither.
func (b *DeleteBuilder[T]) Returning(ctx context.Context) ([]T, error) {
	return returningRows[T](ctx, b.core.model, b.core.sess, &b.core)
}

// stmt is a statement model that renders for a dialect (sqlgen.Update,
// sqlgen.Delete).
type stmt interface {
	Build(d dialect.Dialect) (string, []any, error)
}

// writeBuilder is a WHERE-scoped write builder (updateCore, deleteCore):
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

// returningRows resolves w, a write of the model, with its written rows read back, runs it, and scans
// the rows into []T. It errors on a dialect that cannot return rows from a
// write.
func returningRows[T any](ctx context.Context, model reflect.Type, sess liteorm.Session, w writeBuilder) ([]T, error) {
	out := []T{}
	if err := returningInto(ctx, model, sess, w, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// returningInto is returningRows into the slice of the model that out points to.
func returningInto(ctx context.Context, model reflect.Type, sess liteorm.Session, w writeBuilder, out any) error {
	scan.MustBeModel(model, reflect.TypeOf(out).Elem().Elem())
	d := sess.Dialect()
	if err := checkReturning(d); err != nil {
		return err
	}
	st, err := w.statement(d, true)
	if err != nil {
		return err
	}
	q, args, err := st.Build(d)
	if err != nil {
		return err
	}
	return rowsInto(ctx, sess, out, q, args)
}

// ErrUnfilteredWrite is wrapped by the error an UPDATE or DELETE builder, or
// orm's Repo.DeleteMatching, returns, before running anything, when the statement would
// write every row: it has no Where or Filter, or each of them is known to match every row.
// That is an empty And, a column that is NOT IN an empty list, and what And, Or and Not make
// of such conditions. In the text of a Where or a RawPredicate it is known when the whole
// text, comments aside, tests nothing but empty lists: "a NOT IN ? AND b NOT IN ?" say. An
// explicit Where("1 = 1") writes every row on purpose.
var ErrUnfilteredWrite = errors.New("query: unfiltered write")

// requireWhere refuses a WHERE-less UPDATE/DELETE — a guard against an accidental
// whole-table write. Filters that are all true for every row (an empty And, NOT
// IN of an empty list) count as no WHERE, so an empty filter list never writes the
// whole table. An explicit raw Where("1 = 1") opts in.
func requireWhere(table, verb string, raw []sqlgen.Expr, preds []Predicate, d dialect.Dialect) error {
	if len(raw) == 0 && len(preds) == 0 {
		return unfilteredWriteError{fmt.Errorf("query: refusing a WHERE-less %s on %q — add a Where/Filter (use Where(\"1 = 1\") to affect every row on purpose)", verb, table)}
	}
	for _, e := range raw {
		if !e.MatchesAll(d) {
			return nil
		}
	}
	for _, p := range preds {
		if p.truthOn(d) != truthAlways {
			return nil
		}
	}
	return unfilteredWriteError{fmt.Errorf("query: refusing a %s on %q whose filters match every row — add a Where/Filter that selects rows (use Where(\"1 = 1\") to affect every row on purpose)", verb, table)}
}

func init() {
	of := func(sel any, t reflect.Type) *selectCore {
		b := sel.(Subquery).base()
		scan.MustBeModel(b.model, t)
		return b
	}
	capture.SetWriteWhere(func(sel any, t reflect.Type, verb string, keyed bool) ([]sqlgen.Expr, error) {
		return of(sel, t).writeWhere(verb, keyed)
	})
	capture.SetFiltered(func(sel any, t reflect.Type) (bool, error) { return of(sel, t).filtered() })
	capture.SetBuilder(func(sess liteorm.Session, t reflect.Type) any {
		b := new(SelectBuilder[struct{}])
		b.core.start(sess, t)
		return b
	}, func(ctx context.Context, sel any, t reflect.Type) (liteorm.Rows, scan.Mode, error) {
		b := of(sel, t)
		rows, err := b.query(ctx)
		return rows, b.readMode(), err
	}, func(sel any, t reflect.Type) ([]string, error) {
		q, err := of(sel, t).resolved()
		return q.OrderBy, err
	})
}

// writeWhere returns b's conditions for an UPDATE or DELETE of T's table that verb names
// in errors. Such a statement has no other clause, so one that b has is an error, and so
// are conditions that leave no row out, unless the statement is keyed: it has the key of
// its row beside them.
func (b *selectCore) writeWhere(verb string, keyed bool) ([]sqlgen.Expr, error) {
	if b.buildErr != nil {
		return nil, b.buildErr
	}
	for _, c := range []struct {
		clause string
		set    bool
	}{
		{"an order", len(b.orderTerms) > 0},
		{"a limit", b.sel.HasLimit},
		{"an offset", b.sel.HasOffset},
		{"a join", len(b.sel.Joins) > 0},
		{"a grouping", len(b.groupExprs) > 0 || len(b.sel.Having) > 0},
		{"a DISTINCT", b.sel.Distinct || len(b.distinctOn) > 0},
		{"a projection", b.projects()},
		{"a compound query", len(b.sel.Union) > 0},
		{"a common table expression", len(b.sel.With) > 0},
		{"another source", b.sel.FromSubquery != nil || b.sel.Table != scan.TableNameOf(b.model)},
		{"a row lock", b.sel.Lock != nil},
	} {
		if c.set {
			return nil, fmt.Errorf("query: %s on %q takes conditions only, not %s", verb, scan.TableNameOf(b.model), c.clause)
		}
	}
	d := b.sess.Dialect()
	where, err := renderPreds(b.model, b.sel.Where, b.preds, b.sel.Table, scan.FieldsOfType(b.model), b.scoped())
	if err != nil || keyed {
		return where, err
	}
	return where, requireWhere(b.sel.Table, verb, where[:len(b.sel.Where)], b.preds, d)
}

// filtered reports whether b has a clause that can leave a row of the model's table out (see
// capture.Filtered). A condition counts whatever its values are, so that the answer
// doesn't change with the length of a list.
func (b *selectCore) filtered() (bool, error) {
	return len(b.sel.Where) > 0 || len(b.preds) > 0 || len(b.sel.Joins) > 0 ||
		len(b.groupExprs) > 0 || len(b.sel.Having) > 0 || len(b.distinctOn) > 0 ||
		len(b.sel.Union) > 0 || b.sel.FromSubquery != nil || b.sel.Table != scan.TableNameOf(b.model), b.buildErr
}

// unfilteredWriteError is a refusal from requireWhere: it reads as its own
// message and wraps ErrUnfilteredWrite.
type unfilteredWriteError struct{ error }

func (unfilteredWriteError) Unwrap() error { return ErrUnfilteredWrite }

// outputTypes returns, on an OUTPUT dialect, the SQL type of each returned
// column for the table variable the rows are collected in. A field whose tag
// declares a column type with `type:` gets that type, so the value comes back
// exactly as a plain SELECT of the column returns it; one that declares a
// single-byte text type gets the Unicode type for text instead, which keeps the
// characters of a column whose collation is not the database's. A rowversion,
// which only the server can write, is a BINARY(8). Any other field gets the type
// for the Go type of its stored value (its codec's storage type, for a field with
// a codec). It returns nil on other dialects.
func outputTypes(d dialect.Dialect, t reflect.Type, cols []string) []string {
	if !d.Features().Has(dialect.FeatOutput) {
		return nil
	}
	types := make([]string, len(cols))
	for i, col := range cols {
		goType, sqlType, ok := scan.StorageTypeOf(d, t, col)
		switch {
		case scan.ArgKindOf(d, t, col) == typedarg.VarChar:
			types[i] = sqlgen.OutputColumnType(d, "string")
		case strings.EqualFold(sqlType, "rowversion"), strings.EqualFold(sqlType, "timestamp"):
			types[i] = "BINARY(8)"
		case sqlType != "":
			types[i] = sqlgen.NullableType(d, sqlType)
		case ok:
			types[i] = sqlgen.OutputColumnType(d, goType)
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
	res, err := sess.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}
