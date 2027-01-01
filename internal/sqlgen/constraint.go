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

// LostDeleteActions returns a query that has a row when the server can leave out an ON DELETE
// action of a table with two foreign keys to one other table, without an error, and the
// setting that prevents it. Seen in MySQL 9.7 and 26.10, which run the actions above InnoDB unless
// this setting is on. MySQL 8 and MariaDB have neither the setting nor the fault.
func (mysqlDialect) LostDeleteActions() (query, setting string) {
	return "SHOW GLOBAL VARIABLES WHERE Variable_name = 'innodb_native_foreign_keys' AND Value = 'OFF'", "innodb_native_foreign_keys=ON"
}
