package query

import (
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
)

// Window is an OVER (…) specification. Build it with NewWindow() and chain
// PartitionBy / OrderBy, then attach it to a window function with WindowFunc.Over.
type Window struct {
	partition []Expr
	order     []OrderTerm
}

// NewWindow starts an empty window specification.
func NewWindow() Window { return Window{} }

// PartitionBy adds PARTITION BY columns to the window.
func (w Window) PartitionBy(cols ...Expr) Window {
	w.partition = slices.Concat(w.partition, cols)
	return w
}

// OrderBy adds ORDER BY terms to the window (use Asc/Desc). NULLs are ordered as
// in SelectBuilder.OrderBy.
func (w Window) OrderBy(terms ...OrderTerm) Window {
	w.order = slices.Concat(w.order, terms)
	return w
}

// render renders w. mayBeNull reports whether a column can be NULL in the window's rows.
func (w Window) render(d dialect.Dialect, mayBeNull func(OrderTerm) bool) string {
	var parts []string
	if len(w.partition) > 0 {
		ps := make([]string, len(w.partition))
		for i, f := range w.partition {
			ps[i], _ = f.render(d) // partition items are columns; no binds
		}
		parts = append(parts, "PARTITION BY "+strings.Join(ps, ", "))
	}
	if len(w.order) > 0 {
		os := make([]string, len(w.order))
		for i, t := range w.order {
			os[i] = t.renderInto(d, mayBeNull(t))
		}
		parts = append(parts, "ORDER BY "+strings.Join(os, ", "))
	}
	return strings.Join(parts, " ")
}

func (w Window) cols() []string {
	var c []string
	for _, f := range w.partition {
		c = append(c, f.cols...)
	}
	for _, t := range w.order {
		if t.raw == "" {
			c = append(c, t.col.validated()...)
		}
	}
	return c
}

// WindowFunc is a window function (ROW_NUMBER, RANK, LAG, a running SUM, …)
// awaiting its OVER clause. Attach the window and a result alias with Over to get
// a projection Expr for Into.
type WindowFunc struct {
	cols []string
	call func(d dialect.Dialect) string
}

// Over attaches the OVER clause and the result alias, yielding a projection Expr:
// <func> OVER (<window>) AS <alias>.
func (wf WindowFunc) Over(w Window, alias string) Expr {
	cols := slices.Concat(wf.cols, w.cols())
	f := Expr{cols: cols, renderIn: func(mayBeNull func(OrderTerm) bool, d dialect.Dialect) string {
		return wf.call(d) + " OVER (" + w.render(d, mayBeNull) + ") AS " + quoteCol(d, alias)
	}}
	f.render = func(d dialect.Dialect) (string, []any) {
		return f.renderIn(func(OrderTerm) bool { return true }, d), nil
	}
	for _, pf := range w.partition { // surface a bad partition expression rather than swallow it
		if pf.err != nil && f.err == nil {
			f.err = pf.err
		}
		f.parts = append(f.parts, pf.parts...)
	}
	for _, t := range w.order {
		if err := t.check(); err != nil && f.err == nil {
			f.err = err
		}
	}
	return f
}

// RowNumber is ROW_NUMBER(): the position of the row within its window
// partition, from 1, in the window's order.
func RowNumber() WindowFunc {
	return WindowFunc{call: func(dialect.Dialect) string { return "ROW_NUMBER()" }}
}

// Rank is RANK(): the row's rank within its window partition, where rows that
// tie in the window's order share a rank and leave a gap after it.
func Rank() WindowFunc { return WindowFunc{call: func(dialect.Dialect) string { return "RANK()" }} }

// DenseRank is DENSE_RANK(): Rank without gaps after a tie.
func DenseRank() WindowFunc {
	return WindowFunc{call: func(dialect.Dialect) string { return "DENSE_RANK()" }}
}

// Lag is LAG(c, offset): column c of the row offset positions before the
// current one within the window, NULL where there is none.
func Lag[V any](c Column[V], offset int) WindowFunc { return offsetFunc("LAG", c.ref, offset) }

// Lead is LEAD(c, offset): column c of the row offset positions after the
// current one within the window, NULL where there is none.
func Lead[V any](c Column[V], offset int) WindowFunc { return offsetFunc("LEAD", c.ref, offset) }

func offsetFunc(fn string, col colRef, offset int) WindowFunc {
	return WindowFunc{cols: col.validated(), call: func(d dialect.Dialect) string {
		return fn + "(" + col.sql(d) + ", " + strconv.Itoa(offset) + ")"
	}}
}

// WindowSum is SUM(c) over the window: a running total when the window has an
// order, else the partition's total on every row.
func WindowSum[V any](c Column[V]) WindowFunc { return aggWindow(aggSum, c) }

// WindowAvg is AVG(c) over the window, running or per partition as WindowSum.
func WindowAvg[V any](c Column[V]) WindowFunc { return aggWindow(aggAvg, c) }

// WindowCount is COUNT(c) over the window, running or per partition as
// WindowSum; NULLs are not counted.
func WindowCount[V any](c Column[V]) WindowFunc { return aggWindow(aggCount, c) }

// WindowMin is MIN(c) over the window, running or per partition as WindowSum.
func WindowMin[V any](c Column[V]) WindowFunc { return aggWindow(aggMin, c) }

// WindowMax is MAX(c) over the window, running or per partition as WindowSum.
func WindowMax[V any](c Column[V]) WindowFunc { return aggWindow(aggMax, c) }

func aggWindow[V any](fn aggFunc, c Column[V]) WindowFunc {
	return WindowFunc{cols: c.ref.validated(), call: aggOf(fn, c).sql}
}

// ScalarSubquery renders a subquery as a single SELECT-list value: (sub) AS alias.
// The subquery must select exactly one column and yield at most one row per outer
// row; correlate it to the outer query with a raw Where referencing the outer
// table's columns. Use it as a projection Expr in Into — the typed answer to a
// per-row computed value beyond IN/EXISTS. Raw Project remains the escape hatch
// for anything more exotic.
func ScalarSubquery(alias string, sub Subquery) Expr {
	in := sub.base()
	return Expr{
		err: in.validateColumns(),
		render: func(d dialect.Dialect) (string, []any) {
			frag, args, _ := in.fragment(d) // a build error fails the query first, via parts
			return "(" + frag + ") AS " + quoteCol(d, alias), args
		},
		parts: []fragmenter{in},
	}
}
