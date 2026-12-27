package query

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Assignment is one column assignment of an UPDATE, for UpdateBuilder.Set, of
// the update an upsert makes on a conflict, for OnConflictSpec.Set, or of the rows
// that InsertFrom inserts. Build
// it from a typed column, Col or a generated one: To sets a value, ToNull sets
// NULL, ToRaw sets an SQL expression, and Inc and Dec change a number in place.
//
// The column is validated against the model when the statement is built, unless
// it is Unvalidated, and so is its value type (see Column). A column qualified
// (Of) with another table than the one updated is a build error.
type Assignment struct {
	col  colRef
	kind assignKind
	typ  reflect.Type // the column token's V
	val  any          // the value of To, Inc and Dec
	sql  string       // the expression of ToRaw
	args []any
}

// assignKind is what an Assignment sets its column to. The zero value marks an
// Assignment that no Column method built.
type assignKind uint8

const (
	assignValue assignKind = iota + 1
	assignNull
	assignExpr
	assignInc
	assignDec
)

// To assigns the value v, stored as an insert of the model stores the field: a
// field with a codec stores what its codec makes of v. A v that is NULL (a nil
// pointer, an invalid sql.Null) is a build error where ToNull is.
func (c Column[V]) To(v V) Assignment { return c.assign(assignValue, v) }

// ToNull assigns NULL. It is a build error on a primary key, and on a column whose
// field has no value for NULL, so that a read could not give it back: the field must be a
// pointer, a slice, a map or a type that scans NULL itself, such as the sql.Null types. A
// field of any other type takes NULL when its column isn't notnull and either the handle
// has liteorm.WithNullAsZero, which reads it as the zero value, or the field is tagged
// default:null, by which an insert of orm stores NULL for its zero value. ToRaw("NULL") assigns it whatever
// the field is.
func (c Column[V]) ToNull() Assignment { return c.assign(assignNull, nil) }

// ToRaw assigns the raw SQL expression sql, whose "?" markers bind args:
// ToRaw("price * ?", 1.1), or, with UpdateBuilder.From, ToRaw("src.price").
// The expression and args are used as written: no codec applies and no type is
// checked.
//
// A column among args is written into the expression as its name instead of being
// bound: Col[int64]("total").ToRaw("? * ?", qty, price), where qty and price are
// columns. It is the value of the row before the statement, on every backend and
// whatever the order of the assignments. In an upsert, Column.Proposed is the value
// the insert would have stored:
//
//	hits.ToRaw("? + ?", hits, hits.Proposed())
//
// In an insert from a query (InsertFrom) a column is one of the query's row.
//
// Name the columns of an upsert's expression this way. In the text itself a bare
// name is ambiguous on some backends, and MySQL and MariaDB read there the new value
// of a column that an earlier assignment has set.
func (c Column[V]) ToRaw(sql string, args ...any) Assignment {
	a := c.assign(assignExpr, nil)
	a.sql, a.args = sql, args
	return a
}

// Inc adds by to the column (col = col + by). The database does it, so
// concurrent increments don't lose one another. The column must hold a number,
// not one stored through a codec; a NULL stays NULL.
func (c Column[V]) Inc(by V) Assignment { return c.assign(assignInc, by) }

// Dec subtracts by from the column (col = col - by), as Inc adds it.
func (c Column[V]) Dec(by V) Assignment { return c.assign(assignDec, by) }

// ProposedColumn is a column of the row an upsert would have inserted, had it not
// met an existing one. Build it with Column.Proposed and pass it to Column.ToRaw in
// an assignment of OnConflictSpec.Set, or to a RawPredicate in OnConflictSpec.Filter.
// Anywhere else it is an error.
type ProposedColumn struct{ col colRef }

// Proposed is the value that the insert of an upsert proposes for the column. In
// OnConflictSpec.Set and OnConflictSpec.Filter, the column itself is the value of the
// existing row:
//
//	hits.ToRaw("? + ?", hits, hits.Proposed())
//	query.RawPredicate("? < ?", version, version.Proposed())
//
// To store the proposed value as it is, name the column in OnConflictSpec.DoUpdate.
// The insert must write the column.
func (c Column[V]) Proposed() ProposedColumn { return ProposedColumn{c.ref} }

// asRef returns c as an argument that names the column in an expression.
func (c Column[V]) asRef() (ref sqlgen.ColumnRef, col colRef) { return c.ref.asRef() }

func (r colRef) asRef() (ref sqlgen.ColumnRef, col colRef) {
	return sqlgen.ColumnRef{Table: r.tbl, Column: r.name}, r
}

func (p ProposedColumn) asRef() (ref sqlgen.ColumnRef, col colRef) {
	return sqlgen.ColumnRef{Table: p.col.tbl, Column: p.col.name, Proposed: true}, p.col
}

// columnArg is an argument that names a column instead of binding a value: a Column or a
// ProposedColumn.
type columnArg interface {
	asRef() (sqlgen.ColumnRef, colRef)
}

// exprArgs returns args with each column in them, a Column or a ProposedColumn, as a
// reference to it, checked against the
// fields of the model of table.
func exprArgs(args []any, table string, fields scan.Fields) ([]any, error) {
	var out []any
	for i, a := range args {
		c, ok := a.(columnArg)
		if !ok {
			continue
		}
		ref, col := c.asRef()
		if !col.unvalidated && !fields.Has(col.name) {
			return nil, unknownColumn(col.name, table)
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = ref
	}
	if out == nil {
		return args, nil
	}
	return out, nil
}

func (c Column[V]) assign(kind assignKind, v any) Assignment {
	return Assignment{col: c.ref, kind: kind, typ: reflect.TypeFor[V](), val: v}
}

// followed returns a with its columns qualified as they are where they render for d: next to
// another source, one that names no table is the written table's.
func (a *Assignment) followed(d dialect.Dialect) *Assignment {
	s, ok := d.(scopeDialect)
	if !ok {
		return a
	}
	named := func(r colRef) colRef {
		if r.tbl == "" && !r.unvalidated {
			r.tbl = s.source
		}
		return r.followed(d)
	}
	to := *a
	to.col = named(a.col)
	to.args = slices.Clone(a.args)
	for i, arg := range to.args {
		if c, ok := arg.(columnArg); ok {
			if ref, col := c.asRef(); !ref.Proposed {
				to.args[i] = named(col)
			}
		}
	}
	return &to
}

// errEmptyAssignment is the error for an Assignment that no Column method built.
var errEmptyAssignment = errors.New("query: empty Assignment: build one from a column, as in Col[string](\"name\").To(\"x\")")

// clause resolves a, for an update of table on sess, against the fields of its model.
func clause(a *Assignment, table string, fields scan.Fields, sess liteorm.Session) (sqlgen.SetClause, error) {
	set := sqlgen.SetClause{Column: a.col.name}
	if a.kind == 0 {
		return set, errEmptyAssignment
	}
	if a.col.tbl != "" && a.col.tbl != table {
		return set, fmt.Errorf("query: an update of %q cannot assign column %q of %q", table, a.col.name, a.col.tbl)
	}
	f, ok := fields.Of(a.col.name)
	if !ok && !a.col.unvalidated {
		return set, unknownColumn(a.col.name, table)
	}
	var err error
	switch a.kind {
	case assignNull:
		set.Arg, err = nullArg(a, f, ok, table, sess)
	case assignExpr:
		if a.sql == "" {
			return set, fmt.Errorf("query: ToRaw on column %q of table %q has no expression", a.col.name, table)
		}
		set.SQL = a.sql
		set.Args, err = exprArgs(a.args, table, fields)
	case assignInc, assignDec:
		if err = checkNumeric(a, f, table); err == nil {
			set.SQL = "? + ?"
			if a.kind == assignDec {
				set.SQL = "? - ?"
			}
			ref, _ := a.col.asRef()
			set.Args = []any{ref, a.val}
		}
	default:
		set.Arg, err = storedArg(a, f, table, sess)
	}
	return set, err
}

// storedArg returns what a To assignment a of a column with the field f binds.
func storedArg(a *Assignment, f scan.ColumnField, table string, sess liteorm.Session) (any, error) {
	if a.col.unvalidated {
		return a.val, nil
	}
	arg, err := bindField(f, &colArg{col: a.col, typ: a.typ, v: a.val, use: useStore}, table, sess.Dialect())
	if err == nil && isNull(a.val) {
		err = checkNull(a, f, table, sess)
	}
	return arg, err
}

// nullArg returns the NULL that a ToNull assignment a binds, of the kind that the column's
// field f asks for, when the model has it.
func nullArg(a *Assignment, f scan.ColumnField, ok bool, table string, sess liteorm.Session) (any, error) {
	if !ok {
		return nil, nil
	}
	return f.Mark(sess.Dialect(), nil), checkNull(a, f, table, sess)
}

// checkNull rejects NULL for a column that may not hold one, or whose rows the model then
// couldn't read on sess.
func checkNull(a *Assignment, f scan.ColumnField, table string, sess liteorm.Session) error {
	if a.col.unvalidated || f.TakesNull(scan.ModeFor(sess, scan.CheckNone).NullAsZero) {
		return nil
	}
	why := "its field cannot read one: make it a pointer or a sql.Null type, give it default:null, or read NULL as zero with liteorm.WithNullAsZero"
	switch {
	case f.IsKey():
		why = "it is part of the primary key"
	case f.NotNull():
		why = "it is declared notnull"
	}
	return fmt.Errorf("query: column %q of table %q cannot be set to NULL: %s", a.col.name, table, why)
}

// checkNumeric rejects an Inc or Dec of a column that is not a plain
// number, or by something that is not one.
func checkNumeric(a *Assignment, f scan.ColumnField, table string) error {
	if !scan.IsNumeric(a.typ) || isNull(a.val) {
		return fmt.Errorf("query: Inc and Dec change column %q of table %q by a number, not a %s", a.col.name, table, describe(a))
	}
	if a.col.unvalidated {
		return nil
	}
	if _, ok := f.CodecStorage(); ok {
		return fmt.Errorf("query: Inc and Dec cannot change column %q of table %q: its field is stored through a codec", a.col.name, table)
	}
	if !scan.IsNumeric(f.Type()) {
		return fmt.Errorf("query: Inc and Dec cannot change column %q of table %q: its field is a %s", a.col.name, table, f.Type())
	}
	return checkType(f, a.col, a.typ, table)
}

// describe names the operand of an Inc or Dec in an error.
func describe(a *Assignment) string {
	if isNull(a.val) {
		return "NULL"
	}
	return a.typ.String()
}

func init() {
	capture.SetConflictSet(func(assignments any, table string, fields scan.Fields, updatable []string, sess liteorm.Session) ([]sqlgen.SetClause, error) {
		return conflictSet(assignments.([]Assignment), table, fields, updatable, sess)
	})
}

// conflictSet resolves set, what an upsert into table assigns on a conflict, against
// the fields of its model, of which updates may write the columns updatable.
func conflictSet(set []Assignment, table string, fields scan.Fields, updatable []string, sess liteorm.Session) ([]sqlgen.SetClause, error) {
	out := make([]sqlgen.SetClause, len(set))
	for i := range set {
		var err error
		if out[i], err = clause(&set[i], table, fields, sess); err != nil {
			return nil, err
		}
		if col := set[i].col; !col.unvalidated && !slices.Contains(updatable, col.name) {
			return nil, fmt.Errorf("query: upsert on %q cannot update column %q: it is a key the database assigns, or its field is not updatable", table, col.name)
		}
	}
	return out, nil
}
