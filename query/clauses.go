package query

import (
	"context"
	"fmt"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// OrderTerm is one ORDER BY element. Build a typed, column-validated term with
// Asc/Desc (the column is quoted by the dialect), or a raw fragment with
// OrderExpr (the escape hatch). Pass terms to SelectBuilder.OrderBy.
type OrderTerm struct {
	col colRef   // the typed column; unused when raw is set
	dir orderDir // the direction of a typed term
	raw string   // a raw ORDER BY fragment, emitted verbatim
}

// orderDir is the direction of a typed ORDER BY term.
type orderDir uint8

const (
	ascending orderDir = iota + 1
	descending
)

// keyword returns the SQL keyword for dir, empty for the zero value.
func (dir orderDir) keyword() string {
	switch dir {
	case ascending:
		return "ASC"
	case descending:
		return "DESC"
	}
	return ""
}

// Asc orders by a typed column ascending; the column is validated against the
// model (unless it is Unvalidated) and quoted by the dialect (qualified when the
// column carries Of).
func Asc[V any](c Column[V]) OrderTerm { return OrderTerm{col: c.colRef, dir: ascending} }

// Desc orders by a typed column descending.
func Desc[V any](c Column[V]) OrderTerm { return OrderTerm{col: c.colRef, dir: descending} }

// OrderExpr is the raw escape hatch for an ORDER BY term the typed helpers can't
// express (a function, a collation, NULLS FIRST). It is emitted verbatim.
func OrderExpr(raw string) OrderTerm { return OrderTerm{raw: raw} }

func (t OrderTerm) renderInto(d dialect.Dialect) string {
	if t.raw != "" {
		return t.raw
	}
	s := t.col.sql(d)
	if kw := t.dir.keyword(); kw != "" {
		s += " " + kw
	}
	return s
}

// OrderBy adds ORDER BY terms in call order: a typed column with Asc or Desc
// (validated against the model and quoted by the dialect) or a raw fragment
// with OrderExpr (emitted verbatim).
func (b *SelectBuilder[T]) OrderBy(terms ...OrderTerm) *SelectBuilder[T] {
	b.orderTerms = append(b.orderTerms, terms...)
	return b
}

// Expr is a value-type-erased reference to something selectable or groupable —
// a column whose Go type is irrelevant in this position (a typed projection,
// GROUP BY, DISTINCT ON, PARTITION BY), an aggregate, a window function or a
// subquery. Build one from a typed column with Column.Expr, by name with Name,
// from raw SQL with RawExpr, or as an aggregate with SumAs/AvgAs/MinAs/MaxAs/
// CountAs. The referenced columns are validated against the model.
type Expr struct {
	cols   []string
	err    error // a construction error (e.g. an invalid scalar subquery), surfaced by Into
	render func(d dialect.Dialect) (string, []any)
	// subs are the subqueries the expression renders, each built for the
	// query's dialect before it renders (see Predicate.subs).
	subs []Subquery
}

// plainExpr makes an Expr that renders s with no binds.
func plainExpr(cols []string, render func(d dialect.Dialect) string) Expr {
	return Expr{cols: cols, render: func(d dialect.Dialect) (string, []any) { return render(d), nil }}
}

// Expr erases a typed column's value type for a clause position; it is quoted by the dialect
// (qualified when the column carries Of) and validated against the model unless
// the column is Unvalidated.
func (c Column[V]) Expr() Expr {
	return plainExpr(c.validated(), c.sql)
}

// Name references a column by name (quoted by the dialect, validated against the
// model) for a clause position.
func Name(col string) Expr {
	return plainExpr([]string{col}, func(d dialect.Dialect) string { return quoteCol(d, col) })
}

// RawExpr is the raw escape hatch for a selectable/groupable expression; it is
// emitted verbatim and not column-validated.
func RawExpr(raw string) Expr {
	return plainExpr(nil, func(dialect.Dialect) string { return raw })
}

// aggFunc is an SQL aggregate function name.
type aggFunc string

const (
	aggSum   aggFunc = "SUM"
	aggAvg   aggFunc = "AVG"
	aggMin   aggFunc = "MIN"
	aggMax   aggFunc = "MAX"
	aggCount aggFunc = "COUNT"
)

func aggExpr[V any](fn aggFunc, c Column[V], alias string) Expr {
	return plainExpr(c.validated(), func(d dialect.Dialect) string {
		return string(fn) + "(" + c.sql(d) + ") AS " + quoteCol(d, alias)
	})
}

// SumAs is the projection item SUM(c) AS alias, for Into over a grouped query
// alongside the grouped columns. c is validated against the model unless it is
// Unvalidated; AvgAs, MinAs, MaxAs and CountAs work the same way.
func SumAs[V any](c Column[V], alias string) Expr { return aggExpr(aggSum, c, alias) }

// AvgAs is the projection item AVG(c) AS alias (see SumAs).
func AvgAs[V any](c Column[V], alias string) Expr { return aggExpr(aggAvg, c, alias) }

// MinAs is the projection item MIN(c) AS alias (see SumAs).
func MinAs[V any](c Column[V], alias string) Expr { return aggExpr(aggMin, c, alias) }

// MaxAs is the projection item MAX(c) AS alias (see SumAs).
func MaxAs[V any](c Column[V], alias string) Expr { return aggExpr(aggMax, c, alias) }

// CountAs is the projection item COUNT(c) AS alias, counting the non-NULL
// values of c (see SumAs).
func CountAs[V any](c Column[V], alias string) Expr { return aggExpr(aggCount, c, alias) }

// GroupBy adds GROUP BY terms in call order: a typed column through
// Column.Expr or Name (validated against the model and quoted by the dialect)
// or a raw fragment with RawExpr (emitted verbatim).
func (b *SelectBuilder[T]) GroupBy(exprs ...Expr) *SelectBuilder[T] {
	b.groupExprs = append(b.groupExprs, exprs...)
	return b
}

// unknownCol returns an error naming the first of cols not present in known.
func unknownCol[T any](known map[string]bool, cols ...string) error {
	for _, c := range cols {
		if !known[c] {
			return fmt.Errorf("query: unknown column %q on table %q", c, tableName[T]())
		}
	}
	return nil
}

// clauseExpr renders an Expr used in a GROUP BY / DISTINCT ON position (a
// []string clause that can't carry binds): it surfaces the expression's
// construction error and rejects a parameterized expression (e.g. a scalar
// subquery) rather than silently emitting a placeholder with no argument.
func clauseExpr[T any](f Expr, what string, cols map[string]bool, d dialect.Dialect) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if err := unknownCol[T](cols, f.cols...); err != nil {
		return "", err
	}
	if err := buildSubqueries(f.subs, d); err != nil {
		return "", err
	}
	s, args := f.render(d)
	if len(args) > 0 {
		return "", fmt.Errorf("query: a parameterized expression is not supported in %s", what)
	}
	return s, nil
}

// renderClauses validates and renders the typed DISTINCT ON / GROUP BY / ORDER BY
// terms into sel, against T's columns. It is called from resolved after
// predicates.
func (b *SelectBuilder[T]) renderClauses(sel *sqlgen.Select, cols map[string]bool, d dialect.Dialect) error {
	for _, f := range b.distinctOn {
		s, err := clauseExpr[T](f, "DISTINCT ON", cols, d)
		if err != nil {
			return err
		}
		sel.DistinctOn = append(sel.DistinctOn, s)
	}
	for _, f := range b.groupExprs {
		s, err := clauseExpr[T](f, "GROUP BY", cols, d)
		if err != nil {
			return err
		}
		sel.GroupBy = append(sel.GroupBy, s)
	}
	for _, t := range b.orderTerms {
		if t.raw == "" {
			if err := unknownCol[T](cols, t.col.validated()...); err != nil {
				return err
			}
		}
		sel.OrderBy = append(sel.OrderBy, t.renderInto(d))
	}
	return nil
}

// Into runs b projected onto the given expressions and scans each row into R (a
// result struct whose columns match the projection's names/aliases). It is the
// typed projection terminal — column-validated, dialect-quoted — and pairs with
// GroupBy and the aggregate helpers (SumAs …) for grouped aggregates. For a
// fully custom shape, Raw[R] remains the escape hatch.
func Into[T any, R any](ctx context.Context, b *SelectBuilder[T], proj ...Expr) ([]R, error) {
	if len(proj) == 0 {
		return nil, fmt.Errorf("query: Into requires at least one projection expression")
	}
	cols := columnSet[T]()
	d := b.sess.Dialect()
	for _, f := range proj {
		if f.err != nil {
			return nil, f.err
		}
		if err := unknownCol[T](cols, f.cols...); err != nil {
			return nil, err
		}
		if err := buildSubqueries(f.subs, d); err != nil {
			return nil, err
		}
	}
	exprs := make([]sqlgen.Expr, len(proj))
	for i, f := range proj {
		s, a := f.render(d)
		exprs[i] = sqlgen.Expr{SQL: s, Args: a}
	}
	rows, err := b.queryProjected(ctx, exprs)
	if err != nil {
		return nil, err
	}
	return scan.All[R](rows)
}

// Pluck projects a single typed column and returns its values as []V —
// column-validated and dialect-quoted — for the common "give me all the emails /
// ids" read without allocating full rows.
// It honors the builder's filters/order/limit.
func Pluck[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) ([]V, error) {
	f := col.Expr()
	if f.err != nil {
		return nil, f.err
	}
	if err := unknownCol[T](columnSet[T](), f.cols...); err != nil {
		return nil, err
	}
	s, a := f.render(b.sess.Dialect())
	rows, err := b.queryProjected(ctx, []sqlgen.Expr{{SQL: s, Args: a}})
	if err != nil {
		return nil, err
	}
	return scan.Scalars[V](rows)
}

// PluckExpr projects a single raw scalar expression — not a typed column — and
// returns the values as []V. It is the escape-hatch sibling of Pluck for
// aggregates, functions, or implicit columns (MAX(x), COALESCE(a, b), LENGTH(t),
// rowid, a window expression). The expression is emitted verbatim (not
// column-validated) and may carry "?" markers bound by args; it honors the
// builder's filters/order/limit.
func PluckExpr[T any, V any](ctx context.Context, b *SelectBuilder[T], expr string, args ...any) ([]V, error) {
	rows, err := b.queryProjected(ctx, []sqlgen.Expr{{SQL: expr, Args: args}})
	if err != nil {
		return nil, err
	}
	return scan.Scalars[V](rows)
}

// PluckExprFirst is PluckExpr returning only the first row's value (V's zero value
// if no rows) — for a single-scalar read like
// PluckExprFirst[ItemModel, int64](ctx, b, "MAX(updated_count)").
func PluckExprFirst[T any, V any](ctx context.Context, b *SelectBuilder[T], expr string, args ...any) (V, error) {
	var zero V
	vs, err := PluckExpr[T, V](ctx, b, expr, args...)
	if err != nil {
		return zero, err
	}
	if len(vs) == 0 {
		return zero, nil
	}
	return vs[0], nil
}

// Sum is a whole-set aggregate terminal: it runs SELECT SUM(col) over b's
// filters and joins (ignoring its order, limit, offset and row lock) and
// returns the scalar. NULL (an aggregate over no rows) returns the zero value.
// The column is validated against T unless it is Unvalidated, and qualified
// when it carries Of. A grouped, DISTINCT ON or compound b is an error; for
// grouped aggregates use Into with SumAs and its siblings. Avg, Min, Max and
// CountCol work the same way.
func Sum[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[T, V](ctx, b, aggSum, col.colRef)
}

// Avg returns AVG(col) over b's rows as a float64 (see Sum).
func Avg[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (float64, error) {
	return scalarAgg[T, float64](ctx, b, aggAvg, col.colRef)
}

// Min returns MIN(col) over b's rows (see Sum).
func Min[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[T, V](ctx, b, aggMin, col.colRef)
}

// Max returns MAX(col) over b's rows (see Sum).
func Max[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[T, V](ctx, b, aggMax, col.colRef)
}

// CountCol returns COUNT(col) over b's rows: the number of rows whose col is
// not NULL (see Sum). Count counts every row.
func CountCol[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (int64, error) {
	return scalarAgg[T, int64](ctx, b, aggCount, col.colRef)
}

func scalarAgg[T any, R any](ctx context.Context, b *SelectBuilder[T], fn aggFunc, col colRef) (R, error) {
	var zero R
	if err := unknownCol[T](columnSet[T](), col.validated()...); err != nil {
		return zero, err
	}
	sel, err := b.resolved()
	if err != nil {
		return zero, err
	}
	// A whole-set aggregate can't combine with grouping, DISTINCT ON, or a set
	// operation — use Into for grouped aggregates rather than emit wrong SQL.
	if len(sel.GroupBy) > 0 || len(sel.DistinctOn) > 0 || len(sel.Union) > 0 {
		return zero, fmt.Errorf("query: %s is a whole-set aggregate and cannot combine with GroupBy/DistinctOn/set operations — use Into for grouped aggregates", fn)
	}
	wholeSet(&sel)
	sel.Columns = nil
	sel.Projection = []string{string(fn) + "(" + col.sql(b.sess.Dialect()) + ")"}
	rows, err := b.run(ctx, sel)
	if err != nil {
		return zero, err
	}
	return scanScalar[R](rows)
}
