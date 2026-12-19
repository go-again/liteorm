package sqlgen

import (
	"fmt"

	"liteorm.org/dialect"
)

// Conflict is the upsert spec for an INSERT. Columns are the conflict-target
// columns; Update are the columns to overwrite on conflict, and must be non-empty
// unless Nothing is set. On a MERGE dialect (SQL Server) Columns must be
// non-empty, and every conflict and update column must be one of the inserted
// columns; Insert.Build returns an error otherwise.
type Conflict struct {
	Columns []string
	Update  []string
	// Nothing renders ON CONFLICT ... DO NOTHING (ignore the conflicting row)
	// instead of DO UPDATE — the typed form of INSERT OR IGNORE. On MySQL it is a
	// no-op ON DUPLICATE KEY UPDATE; on SQL Server, a MERGE with no WHEN MATCHED arm.
	Nothing bool
}

// Insert is an INSERT statement model with optional multi-row VALUES, upsert,
// and RETURNING/OUTPUT. Identifiers are quoted; values bind as placeholders.
//
// On a dialect with RETURNING the returned columns trail the statement. On a
// dialect with OUTPUT (SQL Server) the statement is rendered as one batch that
// declares a table variable, routes the OUTPUT rows INTO it and ends with a
// SELECT of it, because a bare OUTPUT is rejected on a table with an enabled
// trigger. The table variable's columns are typed by ReturningTypes, which must
// then hold one SQL type per Returning column (from Dialect.ColumnType).
type Insert struct {
	Table          string
	Columns        []string
	Rows           [][]any
	OnConflict     *Conflict
	Returning      []string
	ReturningTypes []string
}

// Build renders ins for the dialect. Upsert syntax and the returning-clause
// shape are selected from the dialect's Feature bits, then the clause is
// assembled here.
func (ins Insert) Build(d dialect.Dialect) (string, []any, error) {
	if len(ins.Rows) == 0 {
		return "", nil, fmt.Errorf("sqlgen: INSERT into %q has no rows", ins.Table)
	}
	if len(ins.Columns) == 0 {
		return "", nil, fmt.Errorf("sqlgen: INSERT into %q has no columns", ins.Table)
	}
	for ri, row := range ins.Rows {
		if len(row) != len(ins.Columns) {
			return "", nil, fmt.Errorf("sqlgen: INSERT into %q row %d has %d values, want %d columns", ins.Table, ri, len(row), len(ins.Columns))
		}
	}
	if c := ins.OnConflict; c != nil && !c.Nothing && len(c.Update) == 0 {
		return "", nil, fmt.Errorf("sqlgen: upsert into %q has no columns to update", ins.Table)
	}
	// MSSQL has no INSERT…ON CONFLICT; an upsert is a MERGE.
	if ins.OnConflict != nil && d.Features().Has(dialect.FeatMerge) {
		if err := ins.checkMerge(); err != nil {
			return "", nil, err
		}
		return ins.buildMerge(d)
	}
	feat := d.Features()
	output := len(ins.Returning) > 0 && feat.Has(dialect.FeatOutput)
	var b []byte
	var args []any
	n := 1

	if output {
		var err error
		if b, err = ins.appendOutputTable(b, d); err != nil {
			return "", nil, err
		}
	}
	b = append(b, "INSERT INTO "...)
	b = d.QuoteIdent(b, ins.Table)
	b = append(b, " ("...)
	for i, c := range ins.Columns {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, c)
	}
	b = append(b, ')')

	// MSSQL OUTPUT goes between the column list and VALUES.
	if output {
		b = appendOutputInto(b, d, ins.Returning)
	}

	b = append(b, " VALUES "...)
	for ri, row := range ins.Rows {
		if ri > 0 {
			b = append(b, ", "...)
		}
		b = append(b, '(')
		for ci := range row {
			if ci > 0 {
				b = append(b, ", "...)
			}
			b = d.AppendPlaceholder(b, n)
			n++
		}
		b = append(b, ')')
		args = append(args, row...)
	}

	if ins.OnConflict != nil {
		var err error
		if b, err = appendUpsert(b, d, ins.OnConflict); err != nil {
			return "", nil, err
		}
	}

	// RETURNING at statement end (pg/sqlite). OUTPUT was already emitted above;
	// its rows are read back from the table variable.
	if len(ins.Returning) > 0 && feat.Has(dialect.FeatReturning) {
		b = appendReturning(b, d, ins.Returning)
	}
	if output {
		b = append(b, "; "...)
		b = appendOutputSelect(b, d, ins.Returning)
	}
	return string(b), args, nil
}

// checkMerge rejects conflict shapes a MERGE cannot express. The MERGE matches
// target rows on the conflict columns and copies values from the source row, so
// it needs at least one conflict column, and every conflict and update column
// must be one of the inserted columns (the source row has no others).
func (ins Insert) checkMerge() error {
	c := ins.OnConflict
	if len(c.Columns) == 0 {
		return fmt.Errorf("sqlgen: upsert into %q needs a conflict column on a MERGE dialect", ins.Table)
	}
	inserted := make(map[string]bool, len(ins.Columns))
	for _, col := range ins.Columns {
		inserted[col] = true
	}
	for _, col := range c.Columns {
		if !inserted[col] {
			return fmt.Errorf("sqlgen: upsert into %q: conflict column %q is not an inserted column", ins.Table, col)
		}
	}
	if !c.Nothing {
		for _, col := range c.Update {
			if !inserted[col] {
				return fmt.Errorf("sqlgen: upsert into %q: update column %q is not an inserted column", ins.Table, col)
			}
		}
	}
	return nil
}

// buildMerge renders an upsert as a T-SQL MERGE (MSSQL), with OUTPUT … INTO a
// table variable for the returning columns.
func (ins Insert) buildMerge(d dialect.Dialect) (string, []any, error) {
	c := ins.OnConflict
	var b []byte
	var args []any
	n := 1
	if len(ins.Returning) > 0 {
		var err error
		if b, err = ins.appendOutputTable(b, d); err != nil {
			return "", nil, err
		}
	}
	b = append(b, "MERGE INTO "...)
	b = d.QuoteIdent(b, ins.Table)
	b = append(b, " AS tgt USING (VALUES "...)
	for ri, row := range ins.Rows {
		if ri > 0 {
			b = append(b, ", "...)
		}
		b = append(b, '(')
		for ci := range row {
			if ci > 0 {
				b = append(b, ", "...)
			}
			b = d.AppendPlaceholder(b, n)
			n++
		}
		b = append(b, ')')
		args = append(args, row...)
	}
	b = append(b, ") AS src ("...)
	b = appendCols(b, d, ins.Columns)
	b = append(b, ") ON "...)
	for i, col := range c.Columns {
		if i > 0 {
			b = append(b, " AND "...)
		}
		b = append(b, "tgt."...)
		b = d.QuoteIdent(b, col)
		b = append(b, " = src."...)
		b = d.QuoteIdent(b, col)
	}
	if !c.Nothing {
		b = append(b, " WHEN MATCHED THEN UPDATE SET "...)
		for i, col := range c.Update {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = append(b, "tgt."...)
			b = d.QuoteIdent(b, col)
			b = append(b, " = src."...)
			b = d.QuoteIdent(b, col)
		}
	}
	b = append(b, " WHEN NOT MATCHED THEN INSERT ("...)
	b = appendCols(b, d, ins.Columns)
	b = append(b, ") VALUES ("...)
	for i, col := range ins.Columns {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, "src."...)
		b = d.QuoteIdent(b, col)
	}
	b = append(b, ')')
	if len(ins.Returning) > 0 {
		b = appendOutputInto(b, d, ins.Returning)
	}
	b = append(b, ';')
	if len(ins.Returning) > 0 {
		b = append(b, ' ')
		b = appendOutputSelect(b, d, ins.Returning)
	}
	return string(b), args, nil
}

// outputTable is the table variable a capturing INSERT or MERGE on an OUTPUT
// dialect collects its OUTPUT rows in.
const outputTable = "@inserted"

// appendOutputTable declares the outputTable variable, one column per Returning
// column typed by ReturningTypes.
func (ins Insert) appendOutputTable(b []byte, d dialect.Dialect) ([]byte, error) {
	if len(ins.ReturningTypes) != len(ins.Returning) {
		return nil, fmt.Errorf("sqlgen: INSERT into %q returns %d columns but has %d returning types", ins.Table, len(ins.Returning), len(ins.ReturningTypes))
	}
	b = append(b, "DECLARE "+outputTable+" TABLE ("...)
	for i, c := range ins.Returning {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, c)
		b = append(b, ' ')
		b = append(b, ins.ReturningTypes[i]...)
	}
	return append(b, "); "...), nil
}

// appendOutputInto renders OUTPUT INSERTED.<cols> INTO the outputTable variable.
func appendOutputInto(b []byte, d dialect.Dialect, cols []string) []byte {
	b = appendOutput(b, d, cols, "INSERTED.")
	return append(b, " INTO "+outputTable...)
}

// appendOutputSelect renders the trailing SELECT that returns the rows collected
// in the outputTable variable.
func appendOutputSelect(b []byte, d dialect.Dialect, cols []string) []byte {
	b = append(b, "SELECT "...)
	b = appendCols(b, d, cols)
	return append(b, " FROM "+outputTable...)
}

// appendOutput renders a T-SQL OUTPUT clause (e.g. `OUTPUT INSERTED."col"`); the
// prefix selects the pseudo-table ("INSERTED." or "DELETED.").
func appendOutput(b []byte, d dialect.Dialect, cols []string, prefix string) []byte {
	b = append(b, " OUTPUT "...)
	for i, c := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, prefix...)
		b = d.QuoteIdent(b, c)
	}
	return b
}

func appendCols(b []byte, d dialect.Dialect, cols []string) []byte {
	for i, col := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, col)
	}
	return b
}

func appendUpsert(b []byte, d dialect.Dialect, c *Conflict) ([]byte, error) {
	feat := d.Features()
	switch {
	case feat.Has(dialect.FeatInsertOnConflict):
		b = append(b, " ON CONFLICT"...)
		if len(c.Columns) > 0 {
			b = append(b, " ("...)
			for i, col := range c.Columns {
				if i > 0 {
					b = append(b, ", "...)
				}
				b = d.QuoteIdent(b, col)
			}
			b = append(b, ')')
		}
		if c.Nothing {
			return append(b, " DO NOTHING"...), nil
		}
		b = append(b, " DO UPDATE SET "...)
		for i, col := range c.Update {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = d.QuoteIdent(b, col)
			b = append(b, " = EXCLUDED."...)
			b = d.QuoteIdent(b, col)
		}
		return b, nil
	case feat.Has(dialect.FeatOnDuplicateKey):
		b = append(b, " ON DUPLICATE KEY UPDATE "...)
		if c.Nothing {
			// MySQL has no DO NOTHING; assign a conflict column to itself as a no-op.
			if len(c.Columns) == 0 {
				return nil, fmt.Errorf("sqlgen: DO NOTHING upsert on %s needs a conflict column", d.Name())
			}
			b = d.QuoteIdent(b, c.Columns[0])
			b = append(b, " = "...)
			b = d.QuoteIdent(b, c.Columns[0])
			return b, nil
		}
		for i, col := range c.Update {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = d.QuoteIdent(b, col)
			b = append(b, " = VALUES("...)
			b = d.QuoteIdent(b, col)
			b = append(b, ')')
		}
		return b, nil
	default:
		// MSSQL MERGE-based upsert is handled separately via buildMerge.
		return nil, fmt.Errorf("sqlgen: dialect %q has no upsert support", d.Name())
	}
}

func appendReturning(b []byte, d dialect.Dialect, cols []string) []byte {
	b = append(b, " RETURNING "...)
	for i, c := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, c)
	}
	return b
}

// SetClause is one column assignment in an UPDATE.
// SetClause assigns a column. By default it binds Arg as a placeholder
// (col = ?); when SQL is non-empty it is a raw assignment expression (col = SQL,
// which may carry "?" markers bound by Args) — used for correlated UPDATE … FROM
// where the value comes from the FROM source.
type SetClause struct {
	Column string
	Arg    any
	SQL    string
	Args   []any
}

// Update is an UPDATE statement model. From, when set, is a correlated
// `FROM <source>` fragment (UPDATE … FROM); it may carry "?" markers.
type Update struct {
	Table     string
	Set       []SetClause
	From      *Expr
	Where     []Expr
	Returning []string
}

// Build renders u. Args bind in clause order: SET, then FROM, then WHERE.
func (u Update) Build(d dialect.Dialect) (string, []any, error) {
	if len(u.Set) == 0 {
		return "", nil, fmt.Errorf("sqlgen: UPDATE %q has no SET clauses", u.Table)
	}
	var b []byte
	var args []any
	n := 1

	b = append(b, "UPDATE "...)
	b = d.QuoteIdent(b, u.Table)
	b = append(b, " SET "...)
	for i, s := range u.Set {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, s.Column)
		b = append(b, " = "...)
		if s.SQL != "" {
			b = appendFragment(b, d, s.SQL, &n)
			args = append(args, s.Args...)
		} else {
			b = d.AppendPlaceholder(b, n)
			n++
			args = append(args, s.Arg)
		}
	}
	// T-SQL OUTPUT sits after SET and before FROM; RETURNING goes at the end.
	if len(u.Returning) > 0 && d.Features().Has(dialect.FeatOutput) {
		b = appendOutput(b, d, u.Returning, "INSERTED.")
	}
	if u.From != nil {
		b = append(b, " FROM "...)
		b = appendFragment(b, d, u.From.SQL, &n)
		args = append(args, u.From.Args...)
	}
	b, args = appendWhere(b, d, u.Where, &n, args)
	if len(u.Returning) > 0 && d.Features().Has(dialect.FeatReturning) {
		b = appendReturning(b, d, u.Returning)
	}
	return string(b), args, nil
}

// Delete is a DELETE statement model.
type Delete struct {
	Table     string
	Where     []Expr
	Returning []string
}

// Build renders del.
func (del Delete) Build(d dialect.Dialect) (string, []any, error) {
	var b []byte
	var args []any
	n := 1
	b = append(b, "DELETE FROM "...)
	b = d.QuoteIdent(b, del.Table)
	// T-SQL OUTPUT (of the DELETED rows) sits before WHERE; RETURNING at the end.
	if len(del.Returning) > 0 && d.Features().Has(dialect.FeatOutput) {
		b = appendOutput(b, d, del.Returning, "DELETED.")
	}
	b, args = appendWhere(b, d, del.Where, &n, args)
	if len(del.Returning) > 0 && d.Features().Has(dialect.FeatReturning) {
		b = appendReturning(b, d, del.Returning)
	}
	return string(b), args, nil
}

func appendWhere(b []byte, d dialect.Dialect, where []Expr, n *int, args []any) ([]byte, []any) {
	return appendAndList(b, d, " WHERE ", where, n, args)
}
