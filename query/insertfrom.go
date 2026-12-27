package query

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
)

// InsertFromBuilder builds an INSERT into T's table of the rows of a query. Start one with
// InsertFrom, then Set the columns and end with Exec or Returning.
type InsertFromBuilder[T any] struct{ core insertFromCore }

// insertFromCore is an InsertFromBuilder without its row type (see selectCore).
type insertFromCore struct {
	model    reflect.Type
	sess     liteorm.Session
	source   *selectCore
	set      []Assignment
	conflict *OnConflictSpec
}

// InsertFrom starts an INSERT into T's table of one row for each row of source, in one
// statement: INSERT INTO … SELECT. Set says what goes into which column:
//
//	kind, resourceID := query.Col[string]("kind"), query.Col[int64]("resource_id")
//	due, seq := query.Col[time.Time]("due_at"), query.Col[int64]("seq")
//	n, err := query.InsertFrom[Work](tx, query.Select[Network](tx).Filter(active.Eq(true))).
//		Set(
//			kind.To("network"),                             // a value
//			resourceID.ToExpr("?", query.Col[int64]("id")), // a column of the source
//			due.ToExpr("now()"),                            // an expression of the database
//			seq.To(0),
//		).
//		OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).
//		Exec(ctx)
//
// Its methods are Set, whose calls add up; OnConflict, which leaves a row out that conflicts
// with an existing one, or updates that; Exec, which returns the number of rows written; and
// Returning, which returns those rows.
//
// Each assignment names the column of T it writes. To stores a value as an insert of a T
// stores the field, with its codec, and To and ToNull refuse a NULL that UpdateBuilder.Set
// refuses. ToExpr is an expression over a row of the source, or an aggregate as in any
// query. A column among its arguments is one of the source, whatever T's columns are called:
// checked against the source's model, as in SelectBuilder.Where, and written with the name
// of its table or alias. In the text of the expression a name is sent as it is. These are
// errors before anything runs: no assignment; a column of T that is unknown or named twice;
// one that an insert of a T doesn't write, by its field's permissions or as a key the
// database assigns, unless the column is Unvalidated; Inc and Dec; and a column that the
// source's model doesn't have.
//
// A column that Set doesn't name gets the default its table has for it, or NULL when it has
// none, and never the zero value of Go. The omitzero and default: of a field say what an
// insert of a T does with a zero field, and here there is none, so a default: counts as far
// as the table has it, which AutoMigrate sees to. A value that is named is stored, a zero
// one also where such a field would leave it to the database. Only an auto-increment column
// may get the next number instead: for a 0 on MySQL and MariaDB, and for a NULL that an
// expression gives there and on SQLite. Neither an autocreatetime nor an autoupdatetime
// column is stamped, as in Update: name it, with To(time.Now()) or an expression.
//
// source is any SelectBuilder, with its filters, joins, groups, order, limit, common table
// expressions and set operations, or a FromSubquery. It is built when the statement runs, for
// sess, and the session it was made with isn't used. A soft-deleted row of the source is one
// of its rows, as in Select. The assignments take the place of its select list, so Project
// has no effect, and Distinct and DistinctOn apply to the assigned values. With a set
// operation (Union, Intersect, Except) the arms keep their select lists, since those decide
// which rows there are, and the assignments read the columns of the result.
//
// T may be the source's model too: the statement reads the rows from before it.
func InsertFrom[T any](sess liteorm.Session, source Subquery) *InsertFromBuilder[T] {
	b := &InsertFromBuilder[T]{insertFromCore{model: reflect.TypeFor[T](), sess: sess}}
	if source != nil {
		b.core.source = source.base()
	}
	return b
}

// Set adds assignments, each of a column of T (see InsertFrom).
func (b *InsertFromBuilder[T]) Set(assignments ...Assignment) *InsertFromBuilder[T] {
	appendAll(&b.core.set, assignments)
	return b
}

// OnConflict says what to do with a row that conflicts with an existing one, as it does for
// Repo.Upsert. The conflict columns must be among those that Set names.
//
// With DoNothing the row is left out, and so is a row of the source that conflicts with an
// earlier one of the same statement. Without columns a conflict on any unique key counts, on
// Postgres and SQLite; the other databases need one. On MySQL and MariaDB a conflict on
// another unique key than the one named counts too, as in Repo.InsertIfAbsent.
//
// Otherwise the existing row is updated: the columns of DoUpdate get the values that the
// insert proposes, and OnConflictSpec.Set assigns others, from a column, which is one of the
// existing row, and its Proposed value. A column of DoUpdate must be among those that Set
// names. Without either, every column that Set names is updated which an upsert of a T
// would update by default. With OnConflictSpec.Filter an existing row that doesn't meet the
// conditions is left as it is, which is no error here; MySQL and MariaDB have no such
// conditions, and the error matches liteorm.ErrUnsupported. No two rows of the source may
// have the same conflict columns then: SQLite, MySQL and MariaDB take them in turn, and
// Postgres and SQL Server return an error. GroupBy or Distinct on the source can see to it.
//
// After a deadlock a statement with OnConflict runs again as that of Repo.InsertIfAbsent
// does: on a *liteorm.DB, a few times, and not in a transaction.
func (b *InsertFromBuilder[T]) OnConflict(oc OnConflictSpec) *InsertFromBuilder[T] {
	b.core.conflict = &oc
	return b
}

// Exec runs the statement and returns the number of rows it inserted, or updated on a
// conflict, without those it left out or left as they were.
func (b *InsertFromBuilder[T]) Exec(ctx context.Context) (int64, error) {
	return b.core.exec(ctx)
}

func (b *insertFromCore) exec(ctx context.Context) (int64, error) {
	ins, err := b.statement()
	if err != nil {
		return 0, err
	}
	return capture.InsertQuery(ctx, b.sess, ins, b.model)
}

// Returning runs the statement and returns the rows that Exec would count as []T, in no
// particular order, an empty, non-nil slice when there is none. As UpdateBuilder.Returning, it is an
// error on MySQL and MariaDB.
func (b *InsertFromBuilder[T]) Returning(ctx context.Context) ([]T, error) {
	out := []T{}
	if err := b.core.returning(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// returning is Returning into the slice of the model that out points to.
func (b *insertFromCore) returning(ctx context.Context, out any) error {
	scan.MustBeModel(b.model, reflect.TypeOf(out).Elem().Elem())
	d := b.sess.Dialect()
	if err := checkReturning(d); err != nil {
		return err
	}
	ins, err := b.statement()
	if err != nil {
		return err
	}
	ins.Returning = scan.ReadColumnsOf(b.model)
	ins.ReturningTypes = outputTypes(d, b.model, ins.Returning)
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	rows := reflect.ValueOf(out).Elem()
	return capture.RetryUpsert(ctx, b.sess, ins, func() error {
		rows.SetLen(0)
		return rowsInto(ctx, b.sess, out, q, args)
	})
}

// statement resolves the INSERT, without its RETURNING.
func (b *insertFromCore) statement() (sqlgen.Insert, error) {
	table := scan.TableNameOf(b.model)
	ins := sqlgen.Insert{Table: table}
	if err := scan.ModelErrorOf(b.model, b.sess.Dialect()); err != nil {
		return ins, err
	}
	if b.source == nil {
		return ins, fmt.Errorf("query: an insert into %q has no query to read its rows from", table)
	}
	if len(b.set) == 0 {
		return ins, fmt.Errorf("query: an insert into %q from a query needs a Set that says what goes into which column", table)
	}
	src, err := b.source.rowSource(b.sess, true)
	if err != nil {
		return ins, err
	}
	creatable := scan.CreateColumnsOf(b.model)
	values := make([]sqlgen.SelectValue, len(b.set))
	for i := range b.set {
		a := &b.set[i]
		if values[i], err = b.value(a, table, creatable, src); err != nil {
			return ins, err
		}
		if slices.ContainsFunc(ins.Columns, func(c string) bool { return strings.EqualFold(c, a.col.name) }) {
			return ins, fmt.Errorf("query: an insert into %q assigns column %q twice", table, a.col.name)
		}
		ins.Columns = append(ins.Columns, a.col.name)
	}
	ins.Query = &sqlgen.InsertQuery{Select: src.sel, Values: values}
	ins.WritesAutoIncrement = scan.WritesAutoIncrement(b.model, ins.Columns, subtract(creatable, ins.Columns))
	if b.conflict != nil {
		for _, u := range b.conflict.Update {
			if b.conflict.Action == UpsertDoUpdate && !slices.Contains(ins.Columns, u) {
				return ins, fmt.Errorf("query: an insert into %q from a query cannot update column %q on a conflict: the assignments of Set give it no value", table, u)
			}
		}
		if ins.OnConflict, err = (repoCore{b.model, b.sess}).conflict(*b.conflict, table, ins.Columns); err != nil {
			return ins, err
		}
	}
	return ins, nil
}

// value resolves the assignment a for an insert into table that reads its rows from src and
// may write the columns creatable.
func (b *insertFromCore) value(a *Assignment, table string, creatable []string, src *rowSource) (sqlgen.SelectValue, error) {
	var v sqlgen.SelectValue
	fail := func(format string, args ...any) (sqlgen.SelectValue, error) {
		return v, fmt.Errorf("query: an insert into %q "+format, append([]any{table}, args...)...)
	}
	if a.kind == 0 {
		return v, errEmptyAssignment
	}
	if a.col.tbl != "" && a.col.tbl != table {
		return fail("cannot assign column %q of %q", a.col.name, a.col.tbl)
	}
	f, ok := scan.FieldsOfType(b.model).Of(a.col.name)
	if !a.col.unvalidated {
		if !ok {
			return v, unknownColumn(a.col.name, table)
		}
		if !slices.Contains(creatable, a.col.name) {
			why := "its field is not creatable (name it Unvalidated to assign it anyway)"
			if key, auto := scan.AutoPrimaryKey(b.model); auto && key == a.col.name {
				why = "the database assigns this key (tag its field omitzero, or noauto, to write it, or name it Unvalidated)"
			}
			return fail("cannot assign column %q: %s", a.col.name, why)
		}
	}
	var err error
	switch a.kind {
	case assignNull:
		v.Arg, err = nullArg(a, f, ok, table, b.sess)
	case assignInc, assignDec:
		return fail("cannot change column %q with Inc or Dec: a new row has no value to change", a.col.name)
	case assignExpr:
		if strings.TrimSpace(a.sql) == "" {
			return v, fmt.Errorf("query: ToExpr on column %q of table %q has no expression", a.col.name, table)
		}
		v.SQL, v.Args, err = src.expr(a.sql, a.args)
	default:
		v.Arg, err = storedArg(a, f, table, b.sess)
	}
	return v, err
}

// rowSource is the query that an insert reads its rows from, resolved, and how an expression
// names its columns.
type rowSource struct {
	model  reflect.Type
	sel    sqlgen.Select
	d      dialect.Dialect
	fields scan.Fields
}

// expr returns the expression text with its column arguments written into it as columns of
// the source.
func (s *rowSource) expr(text string, args []any) (string, []any, error) {
	if err := unknownCol(s.model, s.fields, columnsIn(args)...); err != nil {
		return "", nil, err
	}
	e, err := nameArgsOf(s.d, sqlgen.Expr{SQL: text, Args: args}, "expression")
	return e.SQL, e.Args, err
}

// rowSource resolves b for a statement of sess that gives it a select list of its own. A set
// operation needs the select lists of its arms, so it becomes a derived table with the name
// of b's source, and what applies to it as a whole goes on that: with distinct also Distinct
// and DistinctOn, which are otherwise those of b's own arm.
//
// The typed terms of ORDER BY name their table, since a name alone can also be that of an
// item in the select list.
func (b *selectCore) rowSource(sess liteorm.Session, distinct bool) (*rowSource, error) {
	q := *b
	q.sess = sess
	name, own := b.source(), scan.TableNameOf(b.model)
	q.orderTerms = slices.Clone(b.orderTerms)
	for i := range q.orderTerms {
		if col := &q.orderTerms[i].col; col.name != "" && col.tbl == "" && !col.unvalidated {
			col.tbl = name
		}
	}
	d := sess.Dialect()
	if b.sel.FromSubquery == nil && own != name || hasParts(b.preds) {
		d = scopeDialect{Dialect: d, scopes: []scope{q.scope()}}
	}
	if len(b.sel.Union) > 0 {
		arms := *b
		arms.sess, arms.orderTerms, arms.sel.OrderBy = sess, nil, nil
		arms.sel.HasLimit, arms.sel.HasOffset = false, false
		if distinct {
			arms.sel.Distinct, arms.distinctOn = false, nil
		}
		sel, err := arms.resolvedOn(d)
		if err != nil {
			return nil, err
		}
		with := sel.With
		sel.With = nil
		q = selectCore{model: b.model, sess: sess, orderTerms: q.orderTerms, sel: sqlgen.Select{
			With: with, FromSubquery: &sel, FromAlias: name, OrderBy: b.sel.OrderBy,
			Limit: b.sel.Limit, HasLimit: b.sel.HasLimit, Offset: b.sel.Offset, HasOffset: b.sel.HasOffset,
		}}
		if distinct {
			q.sel.Distinct, q.distinctOn = b.sel.Distinct, b.distinctOn
		}
	}
	sel, err := q.resolvedOn(d)
	if err != nil {
		return nil, err
	}
	return &rowSource{model: b.model, sel: sel, d: beside(d, name), fields: scan.FieldsOfType(b.model)}, nil
}
