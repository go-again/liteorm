package sqlgen

import "liteorm.org/dialect"

// EqExprs returns one `quoted(col) = ?` term per column, binding vals[i] to
// cols[i]; ANDed together they match a row by its key columns. vals must hold
// one value per column.
func EqExprs(d dialect.Dialect, cols []string, vals []any) []Expr {
	out := make([]Expr, len(cols))
	for i, c := range cols {
		out[i] = Expr{SQL: string(d.QuoteIdent(nil, c)) + " = ?", Args: []any{vals[i]}}
	}
	return out
}
