package dialect

// SchemaChangeLocker is an optional capability for serialising the schema
// changes of concurrent sessions, the creation of a table included: a table
// that does not exist yet can't be locked with a [TableLocker].
//
// LockSchemaChangesSQL returns a query yielding one row with one integer: 1 once
// the session holds the lock, 0 when it could not be taken. It waits while
// another session holds the lock, which covers the connected database and only
// the sessions that ask for it. When UnlockSchemaChangesSQL returns "", the
// query must run in a transaction and the lock ends with it (Postgres, SQL
// Server). Otherwise the lock belongs to the connection, and the returned
// statement, run on the same connection, releases it (MySQL).
//
// Auto-migrate takes the lock before it changes a table. A dialect whose write
// lock covers the whole database implements [DatabaseLocker] instead.
type SchemaChangeLocker interface {
	// LockSchemaChangesSQL returns the query that takes the lock and reports whether
	// it did.
	LockSchemaChangesSQL() string
	// UnlockSchemaChangesSQL returns the statement that releases the lock, or ""
	// when it ends with the transaction.
	UnlockSchemaChangesSQL() string
}

// StringLiteralQuoter is an optional capability for a dialect where the
// standard string literal, '…' with each quote doubled, does not hold every
// string as it is. QuoteStringLiteral returns a literal that evaluates to
// exactly s, whatever the server's SQL mode or settings. Column defaults are
// rendered with it.
type StringLiteralQuoter interface {
	// QuoteStringLiteral returns s as a SQL string literal.
	QuoteStringLiteral(s string) string
}
