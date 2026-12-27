package sqlgen

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// ConflictAction is what an upsert does with a row that conflicts with an
// existing one. The query package names it query.UpsertAction.
type ConflictAction uint8

const (
	// ConflictDoUpdate overwrites the conflicting row's update columns
	// (ON CONFLICT ... DO UPDATE SET). It is the zero value.
	ConflictDoUpdate ConflictAction = iota
	// ConflictDoNothing ignores the conflicting row (ON CONFLICT ... DO NOTHING),
	// the typed form of INSERT OR IGNORE. On MySQL it is a no-op ON DUPLICATE KEY
	// UPDATE; on SQL Server, a MERGE with no WHEN MATCHED arm.
	ConflictDoNothing
)

// String returns "do-update" or "do-nothing"; a value outside the constants
// prints as ConflictAction(n).
func (a ConflictAction) String() string {
	switch a {
	case ConflictDoUpdate:
		return "do-update"
	case ConflictDoNothing:
		return "do-nothing"
	}
	return "ConflictAction(" + strconv.Itoa(int(a)) + ")"
}

// Conflict is the upsert spec for an INSERT. Columns are the conflict-target
// columns; Update are the columns to overwrite on conflict with the values the
// insert proposes, and Set the assignments of any other value, in which a ColumnRef
// names a column of the existing row or of the proposed one. With
// ConflictDoUpdate, one of Update and Set must be non-empty; with ConflictDoNothing
// both must be empty. No column may be assigned twice. Every conflict column must be one of the inserted columns: the insert
// gives any other column a value of the database's choosing, so it would never
// meet the row the caller means. On a MERGE dialect (SQL Server) Columns must be
// non-empty, and every update column must be an inserted one too, or one
// of Insert.Unset. Insert.Build
// returns an error otherwise.
type Conflict struct {
	Columns []string
	Update  []string
	Set     []SetClause
	Action  ConflictAction
	// Where are the conditions, joined by AND, under which ConflictDoUpdate updates the
	// existing row. One that doesn't meet them is left as it is, and the proposed row isn't
	// inserted either. An argument may be a ColumnRef, as in Set. The text names a column of
	// the existing row after ExistingRow, since a bare name is ambiguous on some databases.
	// ON DUPLICATE KEY UPDATE has no conditions, so there Where is an error.
	Where []Expr
	// SoftDeleteColumn, when set, limits the conflict target to the live rows
	// of a soft-delete table, those whose SoftDeleteColumn IS NULL: the rows a
	// live-rows-only unique index constrains. ON CONFLICT renders it as the
	// target's WHERE, which a partial unique index needs to be matched; MERGE
	// adds it to its ON condition, for the target and for the source, so a
	// soft-deleted row is never updated, and one that is written meets no row. ON
	// DUPLICATE KEY UPDATE names no target and takes none: there the index is a
	// functional one that already leaves soft-deleted rows out.
	SoftDeleteColumn string
	// Marks makes an ON DUPLICATE KEY UPDATE that does nothing tell whether it stored
	// the row. Its count of rows doesn't: a row left as it is counts as one, like a new
	// one, on a connection that counts the rows found. Columns may be empty with it, for
	// a conflict on any unique key. Other dialects ignore it.
	Marks *SkipMarks
}

// Without returns c for an insert that leaves the columns unset to the server. A conflict
// column among them has a new value of the server's choosing, which nothing conflicts with,
// so the insert is a plain one, with no Conflict. Unless named says that the caller named
// the columns to update, one left out isn't updated either: the row keeps the value it has.
func (c *Conflict) Without(unset []string, named bool) *Conflict {
	if c == nil || len(unset) == 0 {
		return c
	}
	if slices.ContainsFunc(c.Columns, func(col string) bool { return containsColumn(unset, col) }) {
		return nil
	}
	if named || c.Action != ConflictDoUpdate {
		return c
	}
	out := *c
	out.Update = slices.DeleteFunc(slices.Clone(c.Update), func(col string) bool { return containsColumn(unset, col) })
	if len(out.Update)+len(out.Set) == 0 {
		out.Action = ConflictDoNothing
	}
	return &out
}

// SkipMarks are the last insert ids that an INSERT of one row sets on its connection:
// Stored when it evaluates the row's values, and Skipped in place of that when it meets
// a row with the same key. A key that the database assigns to the row comes before
// either. The last insert id that the statement reports is lost when the table has
// triggers, but the server keeps it for the connection's next statement (see
// LastInsertIDQuery).
//
// Column carries the marks. It is one of the inserted columns, and keeps its value in
// both branches.
type SkipMarks struct {
	Column          string
	Stored, Skipped int64
}

// LastInsertIDQuery reads the last insert id of a connection of a dialect with
// FeatOnDuplicateKey.
const LastInsertIDQuery = "SELECT LAST_INSERT_ID()"

// Insert is an INSERT statement model with optional multi-row VALUES, upsert,
// and RETURNING/OUTPUT. Identifiers are quoted; values bind as placeholders.
//
// On a dialect with RETURNING the returned columns trail the statement. On a
// dialect with OUTPUT (SQL Server) the statement is rendered as one batch that
// declares a table variable, routes the OUTPUT rows INTO it and ends with a
// SELECT of it, because a bare OUTPUT is rejected on a table with an enabled
// trigger. The table variable's columns are typed by ReturningTypes, which must
// then hold one SQL type per Returning column (from Dialect.ColumnType).
//
// Unset names columns of the table the rows give no value for, so that they get
// their defaults. An upsert may update one of them, to its default. LiveIndexed are those
// of them in a unique index of a soft-delete model.
//
// WritesAutoIncrement says that one of Columns is an auto-increment column. On
// a dialect with FeatIdentityInsert the statement is then rendered between SET
// IDENTITY_INSERT table ON and OFF, in one batch with it, unless the table turns out to have
// no such column, as one that a program made by hand. As a batch with parameters it
// runs in a scope of its own, at whose end the server restores the setting, so an error
// that stops the batch before OFF doesn't leave the connection with the setting on.
//
// With Query the rows are those of a query, and Rows is empty. Count applies to it, and to
// Rows with ConflictDoNothing.
type Insert struct {
	Table          string
	Columns        []string
	Rows           [][]any
	Unset          []string
	LiveIndexed    []string
	OnConflict     *Conflict
	Returning      []string
	ReturningTypes []string

	WritesAutoIncrement bool

	Query *InsertQuery
	Count *RowCount
}

// Build renders ins for the dialect. Upsert syntax and the returning-clause
// shape are selected from the dialect's Feature bits, then the clause is
// assembled here.
func (ins Insert) Build(d dialect.Dialect) (string, []any, error) {
	q, args, err := ins.build(d)
	if err != nil || !ins.WritesAutoIncrement || !d.Features().Has(dialect.FeatIdentityInsert) {
		return q, args, err
	}
	table := string(d.QuoteIdent(nil, ins.Table))
	b := append([]byte("IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'"), strings.ReplaceAll(table, "'", "''")...)
	b = append(b, "'), 'TableHasIdentity'), 1) = 1 "...)
	b = append(append(b, "SET IDENTITY_INSERT "...), table...)
	set := len(b)
	b = append(b, " ON; "...)
	b = append(b, strings.TrimSuffix(q, ";")...)
	b = append(b, "; "...)
	b = append(b, b[:set]...)
	return finish(append(b, " OFF"...), args)
}

func (ins Insert) build(d dialect.Dialect) (string, []any, error) {
	if err := ins.validate(); err != nil {
		return "", nil, err
	}
	if ins.Query != nil {
		return ins.buildSelect(d)
	}
	// SQL Server has no INSERT…ON CONFLICT; an upsert is a MERGE.
	if ins.OnConflict != nil && d.Features().Has(dialect.FeatMerge) {
		if err := ins.checkMerge(); err != nil {
			return "", nil, err
		}
		return ins.buildMerge(d)
	}
	output := len(ins.Returning) > 0 && d.Features().Has(dialect.FeatOutput)
	b, err := ins.appendHead(nil, d, output)
	if err != nil {
		return "", nil, err
	}
	if len(ins.Columns)+len(ins.defaulted(d)) == 0 {
		// validate allows this for one row of defaults and no conflict clause.
		if d.Features().Has(dialect.FeatInsertDefaultValues) {
			b = append(b, " DEFAULT VALUES"...)
		} else {
			b = append(b, " () VALUES ()"...)
		}
		return finish(appendReturningTail(b, d, ins.Returning, output, insertedTable), nil)
	}
	n := 1
	b = append(b, " VALUES "...)
	if m := ins.marks(d); m != nil {
		b, args, err := ins.appendMarked(b, d, m)
		if err != nil {
			return "", nil, err
		}
		return finish(b, args)
	}
	b, args := appendValues(b, d, ins.Rows, len(ins.defaulted(d)), &n, nil)
	place(d, args, typedarg.Written)
	if ins.OnConflict != nil {
		if b, args, err = ins.appendUpsert(b, d, &n, args); err != nil {
			return "", nil, err
		}
	}
	return finish(appendReturningTail(b, d, ins.Returning, output, insertedTable), args)
}

// validate rejects an INSERT with no rows, a row whose arity differs from the
// column list, and an upsert that neither updates nor ignores or that names a
// conflict column the insert does not write. An INSERT with
// no columns writes one row of column defaults, so it takes exactly one row and
// no conflict clause.
func (ins Insert) validate() error {
	if ins.Query != nil {
		return ins.checkConflict()
	}
	if len(ins.Rows) == 0 {
		return fmt.Errorf("liteorm: INSERT into %q has no rows", ins.Table)
	}
	if len(ins.Columns) == 0 {
		if ins.OnConflict != nil {
			return fmt.Errorf("liteorm: upsert into %q has no columns", ins.Table)
		}
		if len(ins.Rows) != 1 {
			return fmt.Errorf("liteorm: INSERT into %q has no columns, so it writes one row of defaults; got %d rows", ins.Table, len(ins.Rows))
		}
	}
	for ri, row := range ins.Rows {
		if len(row) != len(ins.Columns) {
			return fmt.Errorf("liteorm: INSERT into %q row %d has %d values, want %d columns", ins.Table, ri, len(row), len(ins.Columns))
		}
	}
	return ins.checkConflict()
}

// checkConflict is validate for the conflict clause.
func (ins Insert) checkConflict() error {
	if c := ins.OnConflict; c != nil {
		switch c.Action {
		case ConflictDoUpdate:
			if len(c.Update)+len(c.Set) == 0 {
				return fmt.Errorf("liteorm: upsert into %q has no columns to update", ins.Table)
			}
			if err := ins.checkAssigned(); err != nil {
				return err
			}
		case ConflictDoNothing:
			if len(c.Update) > 0 {
				return fmt.Errorf("liteorm: upsert into %q: DO NOTHING takes no update columns, got %q", ins.Table, c.Update)
			}
			if len(c.Set) > 0 {
				return fmt.Errorf("liteorm: upsert into %q: DO NOTHING takes no assignments, got one of %q", ins.Table, c.Set[0].Column)
			}
			if len(c.Where) > 0 {
				return fmt.Errorf("liteorm: upsert into %q has conditions for the row to update, but no column to update", ins.Table)
			}
		default:
			return fmt.Errorf("liteorm: upsert into %q: unknown conflict action %d", ins.Table, c.Action)
		}
		for _, col := range c.Columns {
			if !containsColumn(ins.Columns, col) {
				return fmt.Errorf("liteorm: upsert into %q: the insert does not write conflict column %q, so it can never conflict on it; a key the database assigns is written only when its field is tagged noauto, or tagged omitzero and set, or use the columns of a natural unique key", ins.Table, col)
			}
		}
	}
	return nil
}

// checkAssigned rejects an upsert that assigns a column twice, which some databases
// refuse and others settle in favor of the last one, and an assignment or a condition
// that reads the proposed value of a column the insert gives none.
func (ins Insert) checkAssigned() error {
	c := ins.OnConflict
	for _, e := range c.Where {
		if err := ins.checkProposed(e.Args); err != nil {
			return err
		}
	}
	if len(c.Set) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(c.Update)+len(c.Set))
	for _, col := range c.Update {
		seen[strings.ToLower(col)] = true
	}
	for _, s := range c.Set {
		col := strings.ToLower(s.Column)
		if seen[col] {
			return fmt.Errorf("liteorm: upsert into %q assigns column %q twice", ins.Table, s.Column)
		}
		seen[col] = true
		if err := ins.checkProposed(s.Args); err != nil {
			return err
		}
	}
	return nil
}

// checkProposed rejects args when one names the proposed value of a column the insert
// gives none.
func (ins Insert) checkProposed(args []any) error {
	for _, a := range args {
		if r, ok := a.(ColumnRef); ok && r.Proposed && !containsColumn(ins.Columns, r.Column) && !containsColumn(ins.Unset, r.Column) {
			return fmt.Errorf("liteorm: upsert into %q has no proposed value for column %q, which the insert does not write", ins.Table, r.Column)
		}
	}
	return nil
}

// containsColumn reports whether cols has the column col, in any case.
func containsColumn(cols []string, col string) bool {
	return slices.ContainsFunc(cols, func(c string) bool { return strings.EqualFold(c, col) })
}

// appendHead renders `INSERT INTO t (cols)`, or `INSERT INTO t` with no
// columns. With output it is preceded by the
// table-variable declaration and followed by the OUTPUT … INTO clause, which
// T-SQL places between the column list and VALUES.
func (ins Insert) appendHead(b []byte, d dialect.Dialect, output bool) ([]byte, error) {
	if output {
		var err error
		if b, err = appendOutputTable(b, d, "INSERT into", ins.Table, insertedTable, ins.Returning, ins.ReturningTypes); err != nil {
			return nil, err
		}
	}
	b = append(b, "INSERT INTO "...)
	b = d.QuoteIdent(b, ins.Table)
	if cols := slices.Concat(ins.Columns, ins.defaulted(d)); len(cols) > 0 {
		b = append(b, " ("...)
		b = appendCols(b, d, cols)
		b = append(b, ')')
	}
	if output {
		b = appendOutputInto(b, d, ins.Returning, "INSERTED.", insertedTable)
	}
	return b, nil
}

// defaulted returns LiveIndexed where ins writes those columns as DEFAULT instead of leaving
// them out. A server with functional indexes in place of partial ones (MySQL) fills such an
// index before it computes the default of a column that the statement doesn't name, and
// refuses the empty value it finds there.
func (ins Insert) defaulted(d dialect.Dialect) []string {
	if ins.Query != nil || !d.Features().Has(dialect.FeatFunctionalIndex) || d.Features().Has(dialect.FeatPartialIndex) {
		return nil
	}
	return ins.LiveIndexed
}

// appendDefaults writes DEFAULT for each of count columns, after others values.
func appendDefaults(b []byte, others, count int) []byte {
	for i := range count {
		if others+i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, "DEFAULT"...)
	}
	return b
}

// appendValues renders the row tuples of a VALUES list, `(?, ?), (?, ?)`, one
// placeholder per value numbered from *n and a DEFAULT for each of defaults more
// columns, and appends the values to args row by row.
func appendValues(b []byte, d dialect.Dialect, rows [][]any, defaults int, n *int, args []any) ([]byte, []any) {
	for ri, row := range rows {
		if ri > 0 {
			b = append(b, ", "...)
		}
		b = append(b, '(')
		for ci := range row {
			if ci > 0 {
				b = append(b, ", "...)
			}
			b = d.AppendPlaceholder(b, *n)
			*n++
		}
		b = append(appendDefaults(b, len(row), defaults), ')')
		args = append(args, row...)
	}
	return b, args
}

// marks returns the marks that ins sets on d, or nil.
func (ins Insert) marks(d dialect.Dialect) *SkipMarks {
	if ins.OnConflict == nil || !d.Features().Has(dialect.FeatOnDuplicateKey) {
		return nil
	}
	return ins.OnConflict.Marks
}

// appendMarked renders the row of ins, and an ON DUPLICATE KEY UPDATE that changes
// nothing, with the marks m.
func (ins Insert) appendMarked(b []byte, d dialect.Dialect, m *SkipMarks) ([]byte, []any, error) {
	if len(ins.Rows) != 1 || ins.OnConflict.Action != ConflictDoNothing || !slices.Contains(ins.Columns, m.Column) {
		return nil, nil, fmt.Errorf("liteorm: INSERT into %q can only mark a DO NOTHING of one row, on a column it writes", ins.Table)
	}
	var args []any
	n := 1
	bind := func(v any) {
		b = d.AppendPlaceholder(b, n)
		n++
		args = append(args, v)
	}
	b = append(b, '(')
	for i, v := range ins.Rows[0] {
		if i > 0 {
			b = append(b, ", "...)
		}
		if ins.Columns[i] != m.Column {
			bind(v)
			continue
		}
		b = append(b, "IF(LAST_INSERT_ID("...)
		bind(m.Stored)
		b = append(b, "), "...)
		bind(v)
		b = append(b, ", NULL)"...)
	}
	b = appendDefaults(b, len(ins.Columns), len(ins.defaulted(d)))
	b = append(b, ") ON DUPLICATE KEY UPDATE "...)
	b = append(d.QuoteIdent(b, m.Column), " = IF(LAST_INSERT_ID("...)
	bind(m.Skipped)
	b = append(d.QuoteIdent(append(b, "), "...), m.Column), ", "...)
	return append(d.QuoteIdent(b, m.Column), ')'), args, nil
}

// appendReturningTail ends a write statement: RETURNING cols on a RETURNING
// dialect, or, with output, the SELECT of the table variable the OUTPUT rows
// were collected in.
func appendReturningTail(b []byte, d dialect.Dialect, cols []string, output bool, table string) []byte {
	if len(cols) > 0 && d.Features().Has(dialect.FeatReturning) {
		b = append(b, " RETURNING "...)
		b = appendCols(b, d, cols)
	}
	if output {
		b = append(b, "; "...)
		b = appendOutputSelect(b, d, cols, table)
	}
	return b
}

// checkMerge rejects conflict shapes a MERGE cannot express. The MERGE matches
// target rows on the conflict columns and copies values from the source row, so
// it needs at least one conflict column, and every update column must be one of
// the inserted columns (the source row has no others), as validate already
// requires of the conflict columns, or an Unset one, which is updated to its
// default.
func (ins Insert) checkMerge() error {
	c := ins.OnConflict
	if len(c.Columns) == 0 {
		return fmt.Errorf("liteorm: upsert into %q needs a conflict column on a MERGE dialect", ins.Table)
	}
	inserted := make(map[string]bool, len(ins.Columns))
	for _, col := range ins.Columns {
		inserted[col] = true
	}
	if c.Action == ConflictDoUpdate {
		for _, col := range c.Update {
			if !inserted[col] && !slices.Contains(ins.Unset, col) {
				return fmt.Errorf("liteorm: upsert into %q: update column %q is not an inserted column", ins.Table, col)
			}
		}
	}
	return nil
}

// buildMerge renders an upsert as a T-SQL MERGE (SQL Server), with OUTPUT …
// INTO a table variable for the returning columns. The target carries a
// HOLDLOCK (serializable) hint, so the MERGE holds a key-range lock from its
// match to its insert: concurrent upserts of one key queue on that lock instead
// of both finding no row and one failing with a unique violation.
func (ins Insert) buildMerge(d dialect.Dialect) (string, []any, error) {
	c := ins.OnConflict
	returning := len(ins.Returning) > 0
	var b []byte
	if returning {
		var err error
		if b, err = appendOutputTable(b, d, "INSERT into", ins.Table, insertedTable, ins.Returning, ins.ReturningTypes); err != nil {
			return "", nil, err
		}
	}
	b = append(b, "MERGE INTO "...)
	b = d.QuoteIdent(b, ins.Table)
	b = append(b, " WITH (HOLDLOCK) AS tgt"...)
	b, args := ins.appendMergeSource(b, d)
	b = ins.appendMergeMatch(append(b, " ON "...), d)
	if c.Action == ConflictDoUpdate {
		n := len(args) + 1
		var err error
		if b, args, err = ins.appendMergeUpdate(b, d, &n, args); err != nil {
			return "", nil, err
		}
	}
	b = ins.appendMergeInsert(append(b, " WHEN NOT MATCHED"...), d)
	if returning {
		b = appendOutputInto(b, d, ins.Returning, "INSERTED.", insertedTable)
	}
	b = append(b, ';')
	if ins.Count != nil {
		b = append(b, " SELECT ROWCOUNT_BIG()"...)
	}
	if returning {
		b = append(b, ' ')
		b = appendOutputSelect(b, d, ins.Returning, insertedTable)
	}
	return finish(b, args)
}

// appendMergeMatch renders the condition under which a row of the target is the one that a
// row of the source conflicts with.
func (ins Insert) appendMergeMatch(b []byte, d dialect.Dialect) []byte {
	c := ins.OnConflict
	b = appendMergeOn(b, d, c.Columns)
	if c.SoftDeleteColumn == "" {
		return b
	}
	b = append(d.QuoteIdent(append(b, " AND tgt."...), c.SoftDeleteColumn), " IS NULL"...)
	if ins.writesSoftDelete() {
		b = append(d.QuoteIdent(append(b, " AND src."...), c.SoftDeleteColumn), " IS NULL"...)
	}
	return b
}

// appendMergeSource renders the MERGE source, `USING (VALUES …) AS src (cols)`:
// the inserted rows as a derived table named src. The MERGE matches the target on
// the conflict columns before it stores them, so their values are compared.
func (ins Insert) appendMergeSource(b []byte, d dialect.Dialect) ([]byte, []any) {
	n := 1
	b = append(b, " USING (VALUES "...)
	b, args := appendValues(b, d, ins.Rows, 0, &n, nil)
	place(d, args, typedarg.Written)
	for ci, col := range ins.Columns {
		if !containsColumn(ins.OnConflict.Columns, col) {
			continue
		}
		for i := ci; i < len(args); i += len(ins.Columns) {
			place(d, args[i:i+1], typedarg.Compared)
		}
	}
	b = append(b, ") AS src ("...)
	b = appendCols(b, d, ins.Columns)
	return append(b, ')'), args
}

// appendMergeUpdate renders the WHEN MATCHED arm, which updates the target row.
func (ins Insert) appendMergeUpdate(b []byte, d dialect.Dialect, n *int, args []any) ([]byte, []any, error) {
	b, args, err := ins.appendConflictWhere(append(b, " WHEN MATCHED"...), d, " AND ", n, args)
	if err != nil {
		return nil, nil, err
	}
	return ins.appendConflictSet(append(b, " THEN UPDATE SET "...), d, n, args)
}

// appendMergeInsert renders the action of the WHEN NOT MATCHED arm, which inserts the source
// row: `THEN INSERT (cols) VALUES (src.cols)`.
func (ins Insert) appendMergeInsert(b []byte, d dialect.Dialect) []byte {
	b = append(b, " THEN INSERT ("...)
	b = appendCols(b, d, ins.Columns)
	b = append(b, ") VALUES ("...)
	b = appendPrefixedCols(b, d, ins.Columns, "src.")
	return append(b, ')')
}

// The table variables a statement on an OUTPUT dialect collects its OUTPUT rows
// in: the INSERTED rows of an INSERT, MERGE or UPDATE, and the DELETED rows of a
// DELETE.
const (
	insertedTable = "@inserted"
	deletedTable  = "@deleted"
)

// appendOutputTable declares the table variable name, one column per returned
// column typed by types. verb and table name the statement in the error for a
// types slice of the wrong length.
func appendOutputTable(b []byte, d dialect.Dialect, verb, table, name string, cols, types []string) ([]byte, error) {
	if len(types) != len(cols) {
		return nil, fmt.Errorf("liteorm: %s %q returns %d columns but has %d returning types", verb, table, len(cols), len(types))
	}
	b = append(b, "DECLARE "...)
	b = append(b, name...)
	b = append(b, " TABLE ("...)
	for i, c := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, c)
		b = append(b, ' ')
		b = append(b, types[i]...)
	}
	return append(b, "); "...), nil
}

// appendOutputInto renders OUTPUT <prefix><cols> INTO the table variable name;
// prefix selects the pseudo-table ("INSERTED." or "DELETED.").
func appendOutputInto(b []byte, d dialect.Dialect, cols []string, prefix, name string) []byte {
	b = appendOutput(b, d, cols, prefix)
	b = append(b, " INTO "...)
	return append(b, name...)
}

// appendOutputSelect renders the trailing SELECT that returns the rows collected
// in the table variable name.
func appendOutputSelect(b []byte, d dialect.Dialect, cols []string, name string) []byte {
	b = append(b, "SELECT "...)
	b = appendCols(b, d, cols)
	b = append(b, " FROM "...)
	return append(b, name...)
}

// OutputColumnType returns the SQL type of a column of the table variable that
// an UPDATE or DELETE on an OUTPUT dialect collects its returned rows in, for a
// column whose stored values have the canonical Go type goType (see
// scan.StorageType). Fixed-size values
// take the dialect's column type for goType. Text, and any other Go type, take
// NVARCHAR(MAX), so a returned value is never cut to a default string length
// whatever the declared size of its column.
func OutputColumnType(d dialect.Dialect, goType string) string {
	if goclass.Of(goType) != goclass.Text {
		return d.ColumnType(&dialect.Field{GoType: goType})
	}
	return "NVARCHAR(MAX)"
}

// appendOutput renders a T-SQL OUTPUT clause (e.g. `OUTPUT INSERTED."col"`); the
// prefix selects the pseudo-table ("INSERTED." or "DELETED.").
func appendOutput(b []byte, d dialect.Dialect, cols []string, prefix string) []byte {
	b = append(b, " OUTPUT "...)
	return appendPrefixedCols(b, d, cols, prefix)
}

// appendCols renders a comma-separated list of quoted column names.
func appendCols(b []byte, d dialect.Dialect, cols []string) []byte {
	return appendPrefixedCols(b, d, cols, "")
}

// appendPrefixedCols renders a comma-separated list of quoted column names, each
// qualified by prefix (e.g. "src." or "INSERTED.").
func appendPrefixedCols(b []byte, d dialect.Dialect, cols []string, prefix string) []byte {
	for i, col := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, prefix...)
		b = d.QuoteIdent(b, col)
	}
	return b
}

// appendMergeOn renders the MERGE condition, which matches the target and the source
// row on every one of cols.
func appendMergeOn(b []byte, d dialect.Dialect, cols []string) []byte {
	for i, col := range cols {
		if i > 0 {
			b = append(b, " AND "...)
		}
		b = d.QuoteIdent(append(b, "tgt."...), col)
		b = append(b, " = "...)
		b = d.QuoteIdent(append(b, "src."...), col)
	}
	return b
}

// appendUpsert renders the conflict clause of an INSERT in the dialect's upsert
// syntax. A MERGE dialect is rendered by buildMerge instead.
func (ins Insert) appendUpsert(b []byte, d dialect.Dialect, n *int, args []any) ([]byte, []any, error) {
	feat := d.Features()
	switch {
	case feat.Has(dialect.FeatInsertOnConflict):
		return ins.appendOnConflict(b, d, n, args)
	case feat.Has(dialect.FeatOnDuplicateKey):
		return ins.appendOnDuplicateKey(b, d, n, args)
	default:
		return nil, nil, unsupported.Mark(fmt.Errorf("liteorm: dialect %q has no upsert support", d.Name()))
	}
}

// appendOnConflict renders `ON CONFLICT [(cols) [WHERE "col" IS NULL]] DO
// NOTHING | DO UPDATE SET … [WHERE …]`.
func (ins Insert) appendOnConflict(b []byte, d dialect.Dialect, n *int, args []any) ([]byte, []any, error) {
	c := ins.OnConflict
	b = append(b, " ON CONFLICT"...)
	if len(c.Columns) > 0 {
		b = append(b, " ("...)
		b = appendCols(b, d, c.Columns)
		b = append(b, ')')
		if c.SoftDeleteColumn != "" {
			b = append(b, " WHERE "...)
			b = d.QuoteIdent(b, c.SoftDeleteColumn)
			b = append(b, " IS NULL"...)
		}
	}
	if c.Action == ConflictDoNothing {
		return append(b, " DO NOTHING"...), args, nil
	}
	b, args, err := ins.appendConflictSet(append(b, " DO UPDATE SET "...), d, n, args)
	if err != nil {
		return nil, nil, err
	}
	return ins.appendConflictWhere(b, d, " WHERE ", n, args)
}

// appendOnDuplicateKey renders `ON DUPLICATE KEY UPDATE …`. That syntax has no
// DO NOTHING, so ConflictDoNothing assigns a column to itself, a no-op: the first conflict
// column, or without one the first that is written. The row can conflict on any unique key
// either way.
func (ins Insert) appendOnDuplicateKey(b []byte, d dialect.Dialect, n *int, args []any) ([]byte, []any, error) {
	c := ins.OnConflict
	if len(c.Where) > 0 {
		return nil, nil, CheckConflictWhere(d, ins.Table)
	}
	b = append(b, " ON DUPLICATE KEY UPDATE "...)
	if c.Action == ConflictDoNothing {
		if ins.Count != nil {
			col := string(d.QuoteIdent(nil, ins.Count.Column))
			return append(b, col+" = IF("+countVar+" := "+countVar+" - 1, "+col+", "+col+")"...), args, nil
		}
		col := slices.Concat(c.Columns, ins.Columns)[0]
		b = append(d.QuoteIdent(b, col), " = "...)
		return d.QuoteIdent(b, col), args, nil
	}
	return ins.appendConflictSet(b, d, n, args)
}

// appendConflictSet renders the assignments of an upsert that updates the
// conflicting row: each of Update to its proposed value, then those of Set. A MERGE
// names its two rows tgt and src, and has no source value for an Unset column, which
// it updates to its default.
func (ins Insert) appendConflictSet(b []byte, d dialect.Dialect, n *int, args []any) ([]byte, []any, error) {
	c := ins.OnConflict
	merge := d.Features().Has(dialect.FeatMerge)
	set := make([]SetClause, 0, len(c.Update)+len(c.Set))
	for _, col := range c.Update {
		s := SetClause{Column: col, SQL: "?", Args: []any{ColumnRef{Column: col, Proposed: true}}}
		if merge && slices.Contains(ins.Unset, col) {
			s.SQL, s.Args = "DEFAULT", nil
		}
		set = append(set, s)
	}
	set = append(set, c.Set...)
	names := func(b []byte, r ColumnRef) ([]byte, error) { return ins.appendRowColumn(b, d, r) }
	lhs := ""
	if merge {
		lhs = "tgt."
	}
	written := len(args)
	b, args, err := appendSet(b, d, ins.Table, lhs, set, names, n, args)
	if err != nil {
		return nil, nil, err
	}
	place(d, args[written:], typedarg.Written)
	return b, args, nil
}

// CheckConflictWhere returns the error for an upsert into table on a dialect d whose upsert
// has no conditions, and nil for any other d.
func CheckConflictWhere(d dialect.Dialect, table string) error {
	if feat := d.Features(); feat.Has(dialect.FeatInsertOnConflict) || feat.Has(dialect.FeatMerge) {
		return nil
	}
	return unsupported.Mark(fmt.Errorf("liteorm: upsert into %q: the %s dialect has no condition for the update of a conflicting row; insert the row if it is absent, and update it with the condition in a second statement if not", table, d.Name()))
}

// appendConflictWhere renders the conditions of an upsert that updates the conflicting
// row, joined by AND, after keyword, and nothing when there are none.
func (ins Insert) appendConflictWhere(b []byte, d dialect.Dialect, keyword string, n *int, args []any) ([]byte, []any, error) {
	where := make([]Expr, len(ins.OnConflict.Where))
	for i, e := range ins.OnConflict.Where {
		var err error
		if where[i], err = nameColumns(d, e, func(b []byte, r ColumnRef) ([]byte, error) { return ins.appendRowColumn(b, d, r) }); err != nil {
			if errors.Is(err, ErrFewMarkers) {
				err = fmt.Errorf("liteorm: a condition of the upsert into %q has %w: %q", ins.Table, err, e.SQL)
			}
			return nil, nil, err
		}
	}
	compared := len(args)
	b, args = appendAndList(b, d, keyword, where, n, args)
	place(d, args[compared:], typedarg.Compared)
	return b, args, nil
}

// ExistingRow returns the name, quoted, that an upsert into table on d has for the row it
// conflicts with.
func ExistingRow(d dialect.Dialect, table string) string {
	if d.Features().Has(dialect.FeatMerge) {
		return "tgt"
	}
	return string(d.QuoteIdent(nil, table))
}

// appendRowColumn renders r, a column of the existing row of an upsert or of the
// proposed one, as the dialect's upsert syntax names it.
func (ins Insert) appendRowColumn(b []byte, d dialect.Dialect, r ColumnRef) ([]byte, error) {
	if r.Table != "" && r.Table != ins.Table {
		return nil, fmt.Errorf("liteorm: upsert into %q cannot read column %q of %q", ins.Table, r.Column, r.Table)
	}
	feat := d.Features()
	merge := feat.Has(dialect.FeatMerge)
	if !r.Proposed {
		b = append(append(b, ExistingRow(d, ins.Table)...), '.')
		return d.QuoteIdent(b, r.Column), nil
	}
	switch {
	case merge:
		if containsColumn(ins.Unset, r.Column) {
			return nil, unsupported.Mark(fmt.Errorf("liteorm: upsert into %q cannot read the proposed value of column %q on dialect %q: the insert leaves it to the column's default", ins.Table, r.Column, d.Name()))
		}
		return d.QuoteIdent(append(b, "src."...), r.Column), nil
	case feat.Has(dialect.FeatOnDuplicateKey):
		return append(d.QuoteIdent(append(b, "VALUES("...), r.Column), ')'), nil
	}
	return d.QuoteIdent(append(b, "EXCLUDED."...), r.Column), nil
}

// SetClause is one column assignment in an UPDATE or an upsert. By default it binds Arg as a placeholder
// (col = ?); when SQL is non-empty it is a raw assignment expression (col = SQL,
// which may carry "?" markers bound by Args). The marker of a ColumnRef among Args
// is replaced by the column's name.
type SetClause struct {
	Column string
	Arg    any
	SQL    string
	Args   []any
}

// ColumnRef is an argument of a raw assignment expression that names a column
// instead of binding a value: one of the row the statement changes, as it was before
// the statement; one of Table, when that is another source of the statement; or,
// with Proposed, one of the row an upsert would have inserted.
type ColumnRef struct {
	Table    string // the qualifier; "" for the written table
	Column   string
	Proposed bool
}

// appendSet renders the assignments set of a statement that writes table, separated
// by commas, each column after the prefix lhs. names renders a ColumnRef.
func appendSet(b []byte, d dialect.Dialect, table, lhs string, set []SetClause, names func([]byte, ColumnRef) ([]byte, error), n *int, args []any) ([]byte, []any, error) {
	if d.Features().Has(dialect.FeatSequentialSet) {
		var err error
		if set, err = readsFirst(set, table); err != nil {
			return nil, nil, err
		}
	}
	for i, s := range set {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, lhs...)
		b = d.QuoteIdent(b, s.Column)
		b = append(b, " = "...)
		if s.SQL == "" {
			b = d.AppendPlaceholder(b, *n)
			*n++
			args = append(args, s.Arg)
			continue
		}
		e, err := nameColumns(d, Expr{SQL: s.SQL, Args: s.Args, Raw: true}, names)
		if errors.Is(err, ErrFewMarkers) {
			err = fmt.Errorf("liteorm: the expression assigned to column %q has %w: %q", s.Column, err, s.SQL)
		}
		if err != nil {
			return nil, nil, err
		}
		b, args = e.appendTo(b, args, d, n)
	}
	return b, args, nil
}

// nameColumns returns e with its ColumnRef arguments written into the text by names.
func nameColumns(d dialect.Dialect, e Expr, names func([]byte, ColumnRef) ([]byte, error)) (Expr, error) {
	return NameArgs(d, e, func(arg any) (string, error) {
		r, ok := arg.(ColumnRef)
		if !ok {
			return "", nil
		}
		b, err := names(nil, r)
		return string(b), err
	})
}

// readsFirst orders set for a dialect that runs the assignments of a statement one
// after another, so that each expression reads the row as it was before the
// statement, as it does on the others: one that names a column goes before the
// assignment of that column. It keeps the given order otherwise. Assignments that
// each need the other to run last are an error. Only the columns named by a
// ColumnRef are seen, not those in the text of an expression.
func readsFirst(set []SetClause, table string) ([]SetClause, error) {
	reads := func(s SetClause, col string) bool {
		return slices.ContainsFunc(s.Args, func(a any) bool {
			r, ok := a.(ColumnRef)
			return ok && !r.Proposed && (r.Table == "" || r.Table == table) && strings.EqualFold(r.Column, col)
		})
	}
	rest := slices.Clone(set)
	out := make([]SetClause, 0, len(set))
	for len(rest) > 0 {
		next := slices.IndexFunc(rest, func(s SetClause) bool {
			return !slices.ContainsFunc(rest, func(o SetClause) bool {
				return !strings.EqualFold(o.Column, s.Column) && reads(o, s.Column)
			})
		})
		if next < 0 {
			cols := make([]string, len(rest))
			for i, s := range rest {
				cols[i] = s.Column
			}
			return nil, unsupported.Mark(fmt.Errorf("liteorm: the assignments of columns %q of %q read each other's columns, and this database runs them one after another, so no order gives each the value from before the statement", cols, table))
		}
		out = append(out, rest[next])
		rest = slices.Delete(rest, next, next+1)
	}
	return out, nil
}

// Update is an UPDATE statement model. From, when set, is a correlated
// `FROM <source>` fragment (UPDATE … FROM); it may carry "?" markers.
//
// With Returning on a dialect with OUTPUT (SQL Server) the statement is
// rendered as one batch that routes the OUTPUT rows INTO a table variable and
// ends with a SELECT of it, as Insert does, because a bare OUTPUT is rejected on
// a table with an enabled trigger. ReturningTypes must then hold one SQL type
// per Returning column (see OutputColumnType).
//
// With Changes the statement returns the Returning columns twice, first as they
// were before the UPDATE and then as they are after it, under the same names. It
// needs a dialect with FeatReturningOld.
type Update struct {
	Table          string
	Set            []SetClause
	From           *Expr
	Where          []Expr
	Returning      []string
	ReturningTypes []string
	Changes        bool
}

// Build renders u. Args bind in clause order: SET, then FROM, then WHERE. Those
// of SET are written, an expression's included, and the others compared.
func (u Update) Build(d dialect.Dialect) (string, []any, error) {
	if len(u.Set) == 0 {
		return "", nil, fmt.Errorf("liteorm: UPDATE %q has no SET clauses", u.Table)
	}
	if u.Changes && !d.Features().Has(dialect.FeatReturningOld) {
		return "", nil, unsupported.Mark(fmt.Errorf("liteorm: UPDATE %q cannot return its old rows on dialect %q", u.Table, d.Name()))
	}
	if u.From != nil {
		if err := checkUpdateSource(d, u.Table, u.From.SQL); err != nil {
			return "", nil, err
		}
	}
	output := len(u.Returning) > 0 && d.Features().Has(dialect.FeatOutput)
	var b []byte
	var args []any
	n := 1

	if output {
		var err error
		if u.Changes {
			b, err = appendChangesTable(b, d, u.Table, u.Returning, u.ReturningTypes)
		} else {
			b, err = appendOutputTable(b, d, "UPDATE", u.Table, insertedTable, u.Returning, u.ReturningTypes)
		}
		if err != nil {
			return "", nil, err
		}
	}
	b = append(b, "UPDATE "...)
	b = d.QuoteIdent(b, u.Table)
	b = append(b, " SET "...)
	b, args, err := appendSet(b, d, u.Table, "", u.Set, func(b []byte, r ColumnRef) ([]byte, error) {
		if r.Proposed {
			return nil, fmt.Errorf("liteorm: UPDATE %q has no proposed row to read column %q of; only an upsert has", u.Table, r.Column)
		}
		if r.Table != "" {
			b = append(d.QuoteIdent(b, r.Table), '.')
		}
		return d.QuoteIdent(b, r.Column), nil
	}, &n, args)
	if err != nil {
		return "", nil, err
	}
	written := len(args)
	// T-SQL OUTPUT sits after SET and before FROM; RETURNING goes at the end.
	switch {
	case output && u.Changes:
		b = appendChangesInto(b, d, u.Returning)
	case output:
		b = appendOutputInto(b, d, u.Returning, "INSERTED.", insertedTable)
	}
	if u.From != nil {
		b = append(b, " FROM "...)
		b, args = u.From.appendTo(b, args, d, &n)
	}
	b, args = appendWhere(b, d, u.Where, &n, args)
	place(d, args[:written], typedarg.Written)
	place(d, args[written:], typedarg.Compared)
	if u.Changes {
		return finish(appendChangesTail(b, d, u.Returning, output), args)
	}
	if u.From != nil && !output && len(u.Returning) > 0 {
		// Next to the source, the names alone can be columns of either.
		return finish(appendPrefixedCols(append(b, " RETURNING "...), d, u.Returning, string(d.QuoteIdent(nil, u.Table))+"."), args)
	}
	return finish(appendReturningTail(b, d, u.Returning, output, insertedTable), args)
}

// Delete is a DELETE statement model. With Returning on a dialect with OUTPUT
// (SQL Server) it renders the same table-variable batch as Update, so
// ReturningTypes must then hold one SQL type per Returning column.
type Delete struct {
	Table          string
	Where          []Expr
	Returning      []string
	ReturningTypes []string
}

// Build renders del. Every argument is compared.
func (del Delete) Build(d dialect.Dialect) (string, []any, error) {
	output := len(del.Returning) > 0 && d.Features().Has(dialect.FeatOutput)
	var b []byte
	var args []any
	n := 1
	if output {
		var err error
		if b, err = appendOutputTable(b, d, "DELETE from", del.Table, deletedTable, del.Returning, del.ReturningTypes); err != nil {
			return "", nil, err
		}
	}
	b = append(b, "DELETE FROM "...)
	b = d.QuoteIdent(b, del.Table)
	// T-SQL OUTPUT (of the DELETED rows) sits before WHERE; RETURNING at the end.
	if output {
		b = appendOutputInto(b, d, del.Returning, "DELETED.", deletedTable)
	}
	b, args = appendWhere(b, d, del.Where, &n, args)
	place(d, args, typedarg.Compared)
	return finish(appendReturningTail(b, d, del.Returning, output, deletedTable), args)
}

func appendWhere(b []byte, d dialect.Dialect, where []Expr, n *int, args []any) ([]byte, []any) {
	return appendAndList(b, d, " WHERE ", where, n, args)
}
