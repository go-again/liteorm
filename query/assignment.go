package query

import (
	"errors"
	"fmt"
	"reflect"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Assignment is one column assignment of an UPDATE, for UpdateBuilder.Set. Build
// it from a typed column, Col or a generated one: To sets a value, ToNull sets
// NULL, ToExpr sets an SQL expression, and Inc and Dec change a number in place.
//
// The column is validated against the model when the statement is built, unless
// it is Unvalidated, and so is its value type (see Column). A column qualified
// (Of) with another table than the one updated is a build error.
type Assignment struct {
	col  colRef
	kind assignKind
	typ  reflect.Type // the column token's V
	val  any          // the value of To, Inc and Dec
	sql  string       // the expression of ToExpr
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

// ToNull assigns NULL. It is a build error on a primary key, and on a column
// whose field has no value for NULL, so that a read could not give it back: the
// field must be a pointer, a slice, a map or a type that scans NULL itself, such
// as the sql.Null types. ToExpr("NULL") assigns it whatever the field is.
func (c Column[V]) ToNull() Assignment { return c.assign(assignNull, nil) }

// ToExpr assigns the raw SQL expression sql, whose "?" markers bind args:
// ToExpr("price * ?", 1.1), or, with UpdateBuilder.From, ToExpr("src.price").
// The expression and args are used as written: no codec applies and no type is
// checked.
func (c Column[V]) ToExpr(sql string, args ...any) Assignment {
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

func (c Column[V]) assign(kind assignKind, v any) Assignment {
	return Assignment{col: c.colRef, kind: kind, typ: reflect.TypeFor[V](), val: v}
}

// clause resolves a against T, whose columns are known, for an UPDATE of table.
func clause[T any](a Assignment, table string, known map[string]bool, d dialect.Dialect) (sqlgen.SetClause, error) {
	set := sqlgen.SetClause{Column: a.col.name}
	if a.kind == 0 {
		return set, errors.New("query: empty Assignment: build one from a column, as in Col[string](\"name\").To(\"x\")")
	}
	if a.col.tbl != "" && a.col.tbl != table {
		return set, fmt.Errorf("query: an UPDATE of %q cannot assign column %q of %q", table, a.col.name, a.col.tbl)
	}
	if err := unknownCol[T](known, a.col.validated()...); err != nil {
		return set, err
	}
	var err error
	switch a.kind {
	case assignNull:
		err = checkNull[T](a, table, true)
	case assignExpr:
		if a.sql == "" {
			return set, fmt.Errorf("query: ToExpr on column %q of table %q has no expression", a.col.name, table)
		}
		set.SQL, set.Args = a.sql, a.args
	case assignInc, assignDec:
		if err = checkNumeric[T](a, table); err == nil {
			op := " + ?"
			if a.kind == assignDec {
				op = " - ?"
			}
			set.SQL, set.Args = a.col.sql(d)+op, []any{a.val}
		}
	default:
		arg := colArg{col: a.col, typ: a.typ, v: a.val, use: useEqual}
		if set.Arg, err = bindArg[T](arg, table, d); err == nil {
			err = checkNull[T](a, table, isNull(a.val))
		}
	}
	return set, err
}

// checkNull rejects NULL for a column of T whose field has no value for it.
func checkNull[T any](a Assignment, table string, null bool) error {
	if !null || a.col.unvalidated || scan.TakesNull[T](a.col.name) {
		return nil
	}
	return fmt.Errorf("query: column %q of table %q cannot be set to NULL: its field cannot hold one (make it a pointer or a sql.Null type)", a.col.name, table)
}

// checkNumeric rejects an Inc or Dec of a column of T that is not a plain
// number, or by something that is not one.
func checkNumeric[T any](a Assignment, table string) error {
	if !scan.IsNumeric(a.typ) || isNull(a.val) {
		return fmt.Errorf("query: Inc and Dec change column %q of table %q by a number, not a %s", a.col.name, table, describe(a))
	}
	if a.col.unvalidated {
		return nil
	}
	if _, ok := scan.CodecStorage[T](a.col.name); ok {
		return fmt.Errorf("query: Inc and Dec cannot change column %q of table %q: its field is stored through a codec", a.col.name, table)
	}
	if ft, ok := scan.FieldType[T](a.col.name); ok && !scan.IsNumeric(ft) {
		return fmt.Errorf("query: Inc and Dec cannot change column %q of table %q: its field is a %s", a.col.name, table, ft)
	}
	return checkType[T](a.col, a.typ, table)
}

// describe names the operand of an Inc or Dec in an error.
func describe(a Assignment) string {
	if isNull(a.val) {
		return "NULL"
	}
	return a.typ.String()
}
