package capture

import "liteorm.org/internal/sqlgen"

// writeWhereFunc returns the conditions of sel, a *query.SelectBuilder, for a write
// that verb names, keyed when it has the key of its row too.
type writeWhereFunc func(sel any, verb string, keyed bool) ([]sqlgen.Expr, error)

// writeWhere is the resolver the query front-end installs: a view of an orm.Repo
// collects its conditions in its builder.
var writeWhere writeWhereFunc

// SetWriteWhere installs the resolver WriteWhere calls. The query package calls it
// once, when it is initialized.
func SetWriteWhere(f writeWhereFunc) { writeWhere = f }

// WriteWhere returns the WHERE conditions of sel, a *query.SelectBuilder, for an UPDATE
// or DELETE of its table that verb names in errors. It is an error when sel has a
// clause such a statement can't have. It is one too when sel has no condition that
// leaves a row out, unless keyed says that the statement has the key of its row beside
// these conditions.
func WriteWhere(sel any, verb string, keyed bool) ([]sqlgen.Expr, error) {
	return writeWhere(sel, verb, keyed)
}
