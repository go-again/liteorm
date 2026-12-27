package sqlgen

import (
	"fmt"
	"slices"
	"strconv"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// InsertQuery is the query an INSERT takes its rows from, instead of Insert.Rows.
type InsertQuery struct {
	// Select reads the rows. Its select list is Values, whatever Columns, Projection and
	// ProjectionExprs hold, and Distinct and DistinctOn choose among the rows of that list.
	Select Select
	// Values is what each of Insert.Columns gets, in their order.
	Values []SelectValue
}

// SelectValue is one item of the select list of an InsertQuery: Arg, bound, or the
// expression SQL when it isn't empty, whose "?" markers bind Args.
type SelectValue struct {
	Arg  any
	SQL  string
	Args []any
}

// RowCount makes an INSERT that can conflict, or one from a query, tell how many rows it
// stored, those that it updated on a conflict included, where the count of affected rows
// doesn't. An INSERT of given rows takes it with ConflictDoNothing only. On a dialect with
// FeatOutput, whose count includes the rows that triggers write, the statement returns the
// number as its only row. On one with FeatOnDuplicateKey it is the user variable of the
// connection that CountQuery reads, less Start, which CountReset sets before, and with given
// rows plus their number, since only those left out are counted, down; Column is the
// inserted column that carries the counting, and keeps its value. Other dialects ignore it.
type RowCount struct {
	Column string
	Start  int64
}

// countVar is the user variable of RowCount.
const countVar = "@liteorm_rows"

// CountQuery reads what an INSERT with a RowCount has counted, on a dialect with
// FeatOnDuplicateKey.
const CountQuery = "SELECT " + countVar

// CountReset returns the statement that comes before an INSERT with c.
func (c RowCount) CountReset() string {
	return "SET " + countVar + " = " + strconv.FormatInt(c.Start, 10)
}

// The names that the parts of an INSERT from a query have inside it.
const (
	selectedAlias = "_src" // the rows of the query, as a derived table
	selectedCol   = "_c"   // their columns, each with its position after it
	orderCol      = "_ord" // the place of a row in the order of the query
	nthCol        = "_nth" // the place of a row among those with its conflict columns
)

// buildSelect renders ins with Query.
func (ins Insert) buildSelect(d dialect.Dialect) (string, []any, error) {
	if err := ins.checkQuery(d); err != nil {
		return "", nil, err
	}
	feat := d.Features()
	merge := ins.OnConflict != nil && feat.Has(dialect.FeatMerge)
	output := len(ins.Returning) > 0 && feat.Has(dialect.FeatOutput)
	var b []byte
	var args []any
	var err error
	if output {
		if b, err = appendOutputTable(b, d, "INSERT into", ins.Table, insertedTable, ins.Returning, ins.ReturningTypes); err != nil {
			return "", nil, err
		}
	}
	sel := ins.selected(d, merge)
	n := 1
	// T-SQL has the WITH before the whole statement, and MySQL only before the SELECT.
	with := Select{With: sel.With}
	sel.With = nil
	if feat.Has(dialect.FeatMerge) {
		b, args = with.appendWith(b, args, d, &n)
	}
	if merge {
		b, args, err = ins.appendSelectMerge(b, d, sel, output, &n, args)
	} else {
		b, args, err = ins.appendInsertSelect(b, d, with, sel, output, &n, args)
	}
	if err != nil {
		return "", nil, err
	}
	b = appendReturningTail(b, d, ins.Returning, output, insertedTable)
	if ins.Count != nil && feat.Has(dialect.FeatOutput) {
		b = append(b, "; SELECT ROWCOUNT_BIG()"...)
	}
	return finish(b, args)
}

// appendInsertSelect renders `INSERT INTO t (cols) SELECT …` with its conflict clause.
func (ins Insert) appendInsertSelect(b []byte, d dialect.Dialect, with Select, sel selection, output bool, n *int, args []any) ([]byte, []any, error) {
	b = append(b, "INSERT INTO "...)
	b = append(d.QuoteIdent(b, ins.Table), " ("...)
	b = append(appendCols(b, d, ins.Columns), ')')
	if output {
		b = appendOutputInto(b, d, ins.Returning, "INSERTED.", insertedTable)
	}
	b = append(b, ' ')
	if !d.Features().Has(dialect.FeatMerge) {
		b, args = with.appendWith(b, args, d, n)
	}
	from := len(args)
	if _, ok := d.(conflictAfterFrom); !ok && ins.OnConflict != nil && d.Features().Has(dialect.FeatInsertOnConflict) && len(sel.Where) == 0 {
		sel.Where = []Expr{{SQL: "1 = 1"}}
	}
	b, args = sel.appendSelect(b, args, d, n)
	place(d, args[:from], typedarg.Compared)
	placeSelected(d, sel, args[from:])
	if ins.OnConflict == nil {
		return b, args, nil
	}
	return ins.appendUpsert(b, d, n, args)
}

// conflictAfterFrom is implemented by a dialect that reads an ON after the FROM of a SELECT
// as the start of ON CONFLICT where that is what follows. Others, such as SQLite, take it for
// the condition of a join, so that the SELECT needs a WHERE.
type conflictAfterFrom interface{ readsConflictAfterFrom() }

// appendSelectMerge renders a MERGE whose source is sel. Of the rows of sel that have the
// same conflict columns a MERGE would insert each one, so with ConflictDoNothing they are
// numbered and only the first is inserted, by the order of the query when it has one.
// A row with a NULL in one of the columns, or one that a soft-delete index leaves out,
// conflicts with none.
func (ins Insert) appendSelectMerge(b []byte, d dialect.Dialect, sel selection, output bool, n *int, args []any) ([]byte, []any, error) {
	c := ins.OnConflict
	number := c.Action == ConflictDoNothing
	if number {
		sel.ProjectionExprs = append(slices.Clip(sel.ProjectionExprs), Expr{SQL: ins.nth(d, sel.ordered)})
	}
	b = append(b, "MERGE INTO "...)
	b = append(d.QuoteIdent(b, ins.Table), " WITH (HOLDLOCK) AS tgt USING ("...)
	from := len(args)
	b, args = sel.appendSelect(b, args, d, n)
	place(d, args[:from], typedarg.Compared)
	placeSelected(d, sel, args[from:])
	at := from
	for i, e := range sel.ProjectionExprs {
		if i < len(ins.Columns) && containsColumn(c.Columns, ins.Columns[i]) {
			place(d, args[at:at+len(e.Args)], typedarg.Compared)
		}
		at += len(e.Args)
	}
	b = append(b, ") AS src ("...)
	b = appendCols(b, d, ins.Columns)
	if number {
		b = d.QuoteIdent(append(b, ", "...), nthCol)
	}
	b = ins.appendMergeMatch(append(b, ") ON "...), d)
	if c.Action == ConflictDoUpdate {
		var err error
		if b, args, err = ins.appendMergeUpdate(b, d, n, args); err != nil {
			return nil, nil, err
		}
	}
	b = append(b, " WHEN NOT MATCHED"...)
	if number {
		b = append(d.QuoteIdent(append(b, " AND (src."...), nthCol), " = 1"...)
		for _, col := range c.Columns {
			b = append(d.QuoteIdent(append(b, " OR src."...), col), " IS NULL"...)
		}
		if ins.writesSoftDelete() {
			b = append(d.QuoteIdent(append(b, " OR src."...), c.SoftDeleteColumn), " IS NOT NULL"...)
		}
		b = append(b, ')')
	}
	b = ins.appendMergeInsert(b, d)
	if output {
		b = appendOutputInto(b, d, ins.Returning, "INSERTED.", insertedTable)
	}
	if !output && ins.Count == nil {
		b = append(b, ';')
	}
	return b, args, nil
}

// nth returns the expression that numbers the rows of the query with the same values in the
// conflict columns. A bound value is the same in every row, so it isn't needed to tell them
// apart.
func (ins Insert) nth(d dialect.Dialect, ordered bool) string {
	b := []byte("ROW_NUMBER() OVER (")
	keyword := "PARTITION BY "
	for i, col := range ins.Columns {
		live := ins.writesSoftDelete() && col == ins.OnConflict.SoftDeleteColumn
		if ins.Query.Values[i].SQL == "" || !live && !containsColumn(ins.OnConflict.Columns, col) {
			continue
		}
		b = append(b, keyword...)
		if live {
			b = append(d.QuoteIdent(append(b, "CASE WHEN "...), selectedName(i)), " IS NULL THEN 0 ELSE 1 END"...)
		} else {
			b = d.QuoteIdent(b, selectedName(i))
		}
		keyword = ", "
	}
	if keyword == ", " {
		b = append(b, ' ')
	}
	b = append(b, "ORDER BY "...)
	if ordered {
		b = d.QuoteIdent(b, orderCol)
	} else {
		b = append(b, "(SELECT NULL)"...)
	}
	return string(append(b, ')'))
}

// writesSoftDelete reports whether ins writes the column that limits the conflict target to
// the live rows.
func (ins Insert) writesSoftDelete() bool {
	c := ins.OnConflict
	return c.SoftDeleteColumn != "" && containsColumn(ins.Columns, c.SoftDeleteColumn)
}

func selectedName(i int) string { return selectedCol + strconv.Itoa(i+1) }

// selection is the SELECT that an INSERT from a query takes its rows from.
type selection struct {
	Select
	derived bool // the query is a derived table of it
	ordered bool // its rows have their place in the order of the query in orderCol
}

// selected returns the SELECT that gives the values of ins.Columns. Only for a MERGE are its
// rows ordered.
//
// The query becomes a derived table when it is DISTINCT, and for a MERGE or an ON DUPLICATE
// KEY UPDATE, where the names of its tables could be taken for those of ins.Table. A bound
// value then stays outside: a derived table would give it a type of its own, and it makes no
// two rows differ.
func (ins Insert) selected(d dialect.Dialect, merge bool) selection {
	sel := ins.Query.Select
	sel.Columns, sel.Projection = nil, nil
	items := make([]Expr, len(ins.Columns))
	for i, v := range ins.Query.Values {
		if v.SQL == "" {
			items[i] = Expr{SQL: "?", Args: []any{v.Arg}}
			continue
		}
		items[i].SQL, items[i].Args = ExpandLists(d, v.SQL, v.Args)
		items[i].SQL = CloseComment(d, items[i].SQL)
	}
	distinct := sel.Distinct || len(sel.DistinctOn) > 0
	counted := ins.OnConflict != nil && d.Features().Has(dialect.FeatOnDuplicateKey)
	if !distinct && !counted && !merge {
		sel.ProjectionExprs = items
		sel, _ = sel.AliasShadowing(d)
		return selection{Select: sel}
	}
	inner, ordered := sel, false
	inner.With = nil
	inner.ProjectionExprs = nil
	for i := range items {
		if ins.Query.Values[i].SQL == "" {
			continue
		}
		name := string(d.QuoteIdent(nil, selectedName(i)))
		inner.ProjectionExprs = append(inner.ProjectionExprs, Expr{SQL: "(" + items[i].SQL + ") AS " + name, Args: items[i].Args})
		items[i] = Expr{SQL: name}
	}
	if len(inner.OrderBy) > 0 {
		if merge {
			// Rows that DISTINCT finds equal have the same rank, since the order may only name
			// what they are compared by.
			ordered = true
			rank := string(appendTexts([]byte("RANK() OVER (ORDER BY "), MarkerDialect{d}, inner.OrderBy)) + ") AS " + string(d.QuoteIdent(nil, orderCol))
			inner.ProjectionExprs = append(inner.ProjectionExprs, Expr{SQL: rank})
		}
		if !inner.HasLimit && !inner.HasOffset {
			// Without one a derived table has no order, or may not have one.
			inner.HasOffset, inner.Offset = true, 0
		}
	}
	if len(inner.ProjectionExprs) == 0 {
		inner.ProjectionExprs = []Expr{{SQL: "1 AS " + string(d.QuoteIdent(nil, selectedName(0)))}}
	}
	if counted && ins.Count != nil {
		if i := slices.Index(ins.Columns, ins.Count.Column); i >= 0 {
			items[i].SQL = "IF(" + countVar + " := " + countVar + " + 1, " + items[i].SQL + ", NULL)"
		}
	}
	outer := Select{With: sel.With, FromSubquery: &inner, FromAlias: selectedAlias, ProjectionExprs: items}
	return selection{Select: outer, derived: true, ordered: ordered}
}

// placeSelected gives the arguments of sel without its WITH their roles: those of the select
// list are written, and the others compared.
func placeSelected(d dialect.Dialect, sel selection, args []any) {
	written := 0
	for _, e := range sel.ProjectionExprs {
		written += len(e.Args)
	}
	if sel.derived {
		for _, e := range sel.FromSubquery.ProjectionExprs {
			written += len(e.Args)
		}
	}
	place(d, args, typedarg.Compared)
	place(d, args[:written], typedarg.Written)
}

// checkQuery rejects an INSERT from a query that no dialect can render.
func (ins Insert) checkQuery(d dialect.Dialect) error {
	if len(ins.Columns) == 0 {
		return fmt.Errorf("liteorm: INSERT into %q from a query has no columns", ins.Table)
	}
	if len(ins.Query.Values) != len(ins.Columns) {
		return fmt.Errorf("liteorm: INSERT into %q from a query has %d values, want %d columns", ins.Table, len(ins.Query.Values), len(ins.Columns))
	}
	feat := d.Features()
	if ins.OnConflict != nil && feat.Has(dialect.FeatMerge) {
		return ins.checkMerge()
	}
	if ins.OnConflict != nil && !feat.Has(dialect.FeatInsertOnConflict) && !feat.Has(dialect.FeatOnDuplicateKey) {
		return unsupported.Mark(fmt.Errorf("liteorm: dialect %q has no upsert support", d.Name()))
	}
	return nil
}
