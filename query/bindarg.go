package query

import (
	"database/sql/driver"
	"fmt"
	"reflect"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
)

// argUse is how a predicate or an assignment uses the value it binds.
type argUse uint8

const (
	// useEqual compares the column with a value for equality, or stores it.
	useEqual argUse = iota
	// useOrder compares the column with a value for order.
	useOrder
	// useOperand is the operand of some other operator, such as a LIKE pattern:
	// it need not be a value of the column.
	useOperand
)

// colArg is a bind argument that belongs to a column. Rendering a predicate
// yields it in place of the value, since a predicate does not know the model it
// filters; bindArgs then makes it the value to bind.
type colArg struct {
	col colRef
	typ reflect.Type // the column token's V
	v   any
	use argUse
}

func (c Column[V]) arg(v V, use argUse) colArg {
	return colArg{col: c.colRef, typ: reflect.TypeFor[V](), v: v, use: use}
}

// bindArgs replaces each colArg of args, the arguments of a predicate over T
// read from table, with the value to bind.
func bindArgs[T any](args []any, table string, d dialect.Dialect) error {
	for i, a := range args {
		ca, ok := a.(colArg)
		if !ok {
			continue
		}
		v, err := bindArg[T](ca, table, d)
		if err != nil {
			return err
		}
		args[i] = v
	}
	return nil
}

// bindArg returns the value to bind for a: checked against the type of the
// column's field, encoded by its codec and marked for its declared type. A value
// of a column of another source than table, or of one that is Unvalidated, binds
// as it is, since T says nothing about it.
func bindArg[T any](a colArg, table string, d dialect.Dialect) (any, error) {
	if a.col.unvalidated || a.col.tbl != "" && a.col.tbl != table {
		return a.v, nil
	}
	if a.use == useOperand {
		return scan.MarkArg[T](d, a.col.name, a.v), nil
	}
	if err := checkType[T](a.col, a.typ, table); err != nil {
		return nil, err
	}
	if kind, ok := scan.CodecStorage[T](a.col.name); ok && a.use == useOrder && kind != codec.StoreInteger {
		return nil, fmt.Errorf("query: column %q of table %q cannot be compared for order: its field is stored through a codec as %s, which does not order as its values do; use Where to compare the stored form", a.col.name, table, kind)
	}
	return scan.EncodeArg[T](d, a.col.name, a.v)
}

// checkType rejects a column token whose V is another kind of value than the
// field of T it names (see Column).
func checkType[T any](col colRef, v reflect.Type, table string) error {
	ft, ok := scan.FieldType[T](col.name)
	if !ok || scan.KindsMatch(v, ft) {
		return nil
	}
	return fmt.Errorf("query: column %q of table %q is a %s field, which a Col[%s] value does not fit; use a column token of the field's type (or Col[any], which is not checked)", col.name, table, ft, v)
}

// isNull reports whether v binds as NULL.
func isNull(v any) bool {
	if v == nil {
		return true
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return true
	}
	if val, ok := v.(driver.Valuer); ok {
		dv, err := val.Value()
		return err == nil && dv == nil
	}
	return false
}
