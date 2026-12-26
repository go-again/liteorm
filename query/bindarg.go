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
	// useEqual compares the column with a value for equality.
	useEqual argUse = iota
	// useStore stores the value in the column.
	useStore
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

// arg returns v, a value of the type typ, as an argument of the column.
func (r colRef) arg(typ reflect.Type, v any, use argUse) *colArg {
	return &colArg{col: r, typ: typ, v: v, use: use}
}

// bindArgs replaces each colArg of args, the arguments of a predicate over a
// model of the given fields read from table, with the value to bind.
func bindArgs(args []any, fields scan.Fields, table string, d dialect.Dialect) error {
	s, _ := d.(scopeDialect)
	d = plainDialect(d)
	for i, a := range args {
		ca, ok := a.(*colArg)
		if !ok {
			continue
		}
		if s.written != "" && !s.inner {
			moved := *ca
			moved.col = ca.col.moved(s.table, s.written)
			ca = &moved
		}
		v, err := bindArg(ca, fields, table, d)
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
// as it is, since the model says nothing about it.
func bindArg(a *colArg, fields scan.Fields, table string, d dialect.Dialect) (any, error) {
	if !a.col.of(table) {
		return a.v, nil
	}
	f, ok := fields.Of(a.col.name)
	if !ok {
		return a.v, nil
	}
	return bindField(f, a, table, d)
}

// bindField is bindArg for a value of the column's field f.
func bindField(f scan.ColumnField, a *colArg, table string, d dialect.Dialect) (any, error) {
	if a.use == useOperand {
		return f.Mark(d, a.v), nil
	}
	if err := checkType(f, a.col, a.typ, table); err != nil {
		return nil, err
	}
	if kind, ok := f.CodecStorage(); ok && a.use == useOrder && kind != codec.StoreInteger {
		return nil, fmt.Errorf("query: column %q of table %q cannot be compared for order: its field is stored through a codec as %s, which does not order as its values do; use Where to compare the stored form", a.col.name, table, kind)
	}
	if a.use == useStore {
		return f.Store(d, a.v)
	}
	return f.Encode(d, a.v)
}

// checkType rejects a column token whose V is another kind of value than the
// field f it names (see Column).
func checkType(f scan.ColumnField, col colRef, v reflect.Type, table string) error {
	if scan.KindsMatch(v, f.Type()) {
		return nil
	}
	return fmt.Errorf("query: column %q of table %q is a %s field, which a Col[%s] value does not fit; use a column token of the field's type (or Col[any], which is not checked)", col.name, table, f.Type(), v)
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
