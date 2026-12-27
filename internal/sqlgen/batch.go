package sqlgen

import "liteorm.org/dialect"

// MaxBindArgs is the number of bind arguments a statement stays at or under on
// any backend: the size of a keyed IN list, and of a multi-row INSERT on a
// dialect that states no limit of its own (dialect.InsertLimiter). It sits below
// the lowest backend limit (SQL Server accepts 2100 parameters per statement)
// with room for the arguments of other clauses.
const MaxBindArgs = 900

// StatementArgs returns how many arguments a statement on d can bind at most.
func StatementArgs(d dialect.Dialect) int {
	if l, ok := d.(interface{ StatementArgs() int }); ok {
		return l.StatementArgs()
	}
	return 32766 // SQLite
}

// StatementArgs returns the most parameters that the wire protocol can count.
func (postgresDialect) StatementArgs() int { return 65535 }

// StatementArgs returns the most placeholders that a prepared statement takes.
func (mysqlDialect) StatementArgs() int { return 65535 }

// StatementArgs returns what the server's 2100 parameters leave beside the two of the driver's
// sp_executesql call.
func (mssqlDialect) StatementArgs() int { return 2098 }

// RowsPerInsert returns how many rows of cols columns each multi-row INSERT on d
// carries when inserting total rows in batches of requested: requested, or total
// when requested <= 0, capped by d's insert limits (dialect.InsertLimiter, else
// MaxBindArgs bind arguments), and never less than one row.
func RowsPerInsert(d dialect.Dialect, requested, total, cols int) int {
	if requested <= 0 {
		requested = total
	}
	maxArgs, maxRows := MaxBindArgs, 0
	if l, ok := d.(dialect.InsertLimiter); ok {
		maxArgs, maxRows = l.MaxInsertArgs(), l.MaxInsertRows()
	}
	n := min(requested, maxArgs/max(1, cols))
	if maxRows > 0 {
		n = min(n, maxRows)
	}
	return max(1, n)
}

// MaxInsertArgs is well under the 65,535 parameters the wire protocol can count,
// because the server parses and plans every placeholder of a statement.
func (postgresDialect) MaxInsertArgs() int { return serverInsertArgs }

// MaxInsertRows returns 0: a VALUES list takes any number of rows.
func (postgresDialect) MaxInsertRows() int { return 0 }

// MaxInsertArgs is well under the 65,535 placeholders a prepared statement takes,
// because the server parses every one of them.
func (mysqlDialect) MaxInsertArgs() int { return serverInsertArgs }

// MaxInsertRows returns 0: a VALUES list takes any number of rows.
func (mysqlDialect) MaxInsertRows() int { return 0 }

// MaxInsertArgs leaves room under SQL Server's 2100 parameters per request, two
// of which the driver's sp_executesql call takes.
func (mssqlDialect) MaxInsertArgs() int { return 2000 }

// MaxInsertRows is the most rows T-SQL accepts in one INSERT … VALUES.
func (mssqlDialect) MaxInsertRows() int { return 1000 }

// serverInsertArgs is the insert cap on Postgres and MySQL. Up to about this
// size, fewer and larger statements make a bulk insert markedly faster; beyond it
// the statement text and its arguments grow for little further gain.
const serverInsertArgs = 10000
