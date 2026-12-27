package capture

import (
	"context"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
)

// builderFuncs are what the query front-end lends the orm one, which knows the type of a
// model only at runtime, while a *query.SelectBuilder is made for a type parameter. sel is a
// *query.SelectBuilder of any type.
type builderFuncs struct {
	newSelect func(sess liteorm.Session, t reflect.Type) any
	rows      func(ctx context.Context, sel any, t reflect.Type) (liteorm.Rows, scan.Mode, error)
	orderBy   func(sel any, t reflect.Type) ([]string, error)
}

var builder builderFuncs

// SetBuilder installs the functions that NewSelect, Rows and OrderBy call. The query package calls it
// once, when it is initialized.
func SetBuilder(newSelect func(liteorm.Session, reflect.Type) any, rows func(context.Context, any, reflect.Type) (liteorm.Rows, scan.Mode, error), orderBy func(any, reflect.Type) ([]string, error)) {
	builder = builderFuncs{newSelect, rows, orderBy}
}

// NewSelect returns a *query.SelectBuilder[struct{}] that selects the rows of the model t.
// All builders have one underlying type, so it converts to a *query.SelectBuilder of t.
func NewSelect(sess liteorm.Session, t reflect.Type) any { return builder.newSelect(sess, t) }

// Rows runs sel, a *query.SelectBuilder, and returns its rows with the mode they are read
// in. It panics when they aren't to be read as t, the model of sel.
func Rows(ctx context.Context, sel any, t reflect.Type) (liteorm.Rows, scan.Mode, error) {
	return builder.rows(ctx, sel, t)
}

// OrderBy returns the terms of the ORDER BY of sel, a *query.SelectBuilder of the model t, as
// SQL for its session. It panics when t isn't its model.
func OrderBy(sel any, t reflect.Type) ([]string, error) { return builder.orderBy(sel, t) }
