package sqlgen

import "liteorm.org/dialect"

// AddConstraintSQL returns the statement that adds a table constraint to a table that
// exists. The server checks every row before it returns. The ORM's option for missing
// foreign keys calls it through an interface of its own; SQLite has no such statement.
func (d postgresDialect) AddConstraintSQL(table, constraint string) string {
	return addConstraintSQL(d, table, constraint)
}

// AddConstraintSQL is the same on MySQL, which commits the caller's transaction.
func (d mysqlDialect) AddConstraintSQL(table, constraint string) string {
	return addConstraintSQL(d, table, constraint)
}

// AddConstraintSQL is the same on SQL Server, where WITH CHECK is the default of a new
// constraint.
func (d mssqlDialect) AddConstraintSQL(table, constraint string) string {
	return addConstraintSQL(d, table, constraint)
}

func addConstraintSQL(d dialect.Dialect, table, constraint string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " ADD " + constraint
}
