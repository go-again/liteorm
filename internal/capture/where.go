package capture

import (
	"reflect"

	"liteorm.org/internal/sqlgen"
)

// writeWhereFunc returns the conditions of sel, a *query.SelectBuilder of the model t, for
// a write that verb names, keyed when it has the key of its row too.
type writeWhereFunc func(sel any, t reflect.Type, verb string, keyed bool) ([]sqlgen.Expr, error)

// writeWhere is the resolver the query front-end installs: a view of an orm.Repo
// collects its conditions in its builder.
var writeWhere writeWhereFunc

// SetWriteWhere installs the resolver WriteWhere calls. The query package calls it
// once, when it is initialized.
func SetWriteWhere(f writeWhereFunc) { writeWhere = f }

// WriteWhere returns the WHERE conditions of sel, a *query.SelectBuilder, for an UPDATE
// or DELETE of its table that verb names in errors. It panics when t isn't the model of
// sel. It is an error when sel has a clause such a statement can't have. It is one too
// when sel has no condition that leaves a row out, unless keyed says that the statement has
// the key of its row beside these conditions.
func WriteWhere(sel any, t reflect.Type, verb string, keyed bool) ([]sqlgen.Expr, error) {
	return writeWhere(sel, t, verb, keyed)
}

// filtered is the resolver the query front-end installs for Filtered.
var filtered func(sel any, t reflect.Type) (bool, error)

// SetFiltered installs the resolver Filtered calls. The query package calls it once, when
// it is initialized.
func SetFiltered(f func(sel any, t reflect.Type) (bool, error)) { filtered = f }

// Filtered reports whether sel, a *query.SelectBuilder, has a clause that can leave a row
// of its table out: a condition, a join, a grouping, a DISTINCT ON, a compound query or
// another source. An order, a limit and an offset don't count, nor does a clause that only
// says how the rows are read. It panics when t isn't the model of sel.
func Filtered(sel any, t reflect.Type) (bool, error) { return filtered(sel, t) }
