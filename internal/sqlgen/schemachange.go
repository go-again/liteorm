package sqlgen

import (
	"encoding/hex"
	"strings"

	"liteorm.org/dialect"
)

// StringLiteral returns d's literal for s: through dialect.StringLiteralQuoter
// where d has it, else the standard '…' with each quote doubled.
func StringLiteral(d dialect.Dialect, s string) string {
	if q, ok := d.(dialect.StringLiteralQuoter); ok {
		return q.QuoteStringLiteral(s)
	}
	return sqlLit(s)
}

// --- Schema-change locks (dialect.SchemaChangeLocker) ------------------------

// LockSchemaChangesSQL takes a transaction-level advisory lock, which is local
// to the connected database. The key spells "liteorm" in ASCII.
func (postgresDialect) LockSchemaChangesSQL() string {
	return "SELECT 1 FROM pg_advisory_xact_lock(30515246123676269)"
}

// UnlockSchemaChangesSQL returns "": the lock ends with its transaction.
func (postgresDialect) UnlockSchemaChangesSQL() string { return "" }

// mysqlSchemaLock names the lock after the connected database, since GET_LOCK
// names are server-wide; the hash keeps it within the 64 characters allowed.
const mysqlSchemaLock = "CONCAT('liteorm.schema.', MD5(COALESCE(DATABASE(), '')))"

// LockSchemaChangesSQL takes a named lock held by the connection, waiting up to
// a year: MySQL and MariaDB disagree on what a negative timeout means.
func (mysqlDialect) LockSchemaChangesSQL() string {
	return "SELECT COALESCE(GET_LOCK(" + mysqlSchemaLock + ", 31536000), 0)"
}

// UnlockSchemaChangesSQL releases the connection's named lock.
func (mysqlDialect) UnlockSchemaChangesSQL() string {
	return "DO RELEASE_LOCK(" + mysqlSchemaLock + ")"
}

// LockSchemaChangesSQL takes a transaction-owned application lock, which is
// local to the connected database. It waits as long as the session's
// LOCK_TIMEOUT allows; sp_getapplock reports a failure in its return code only.
func (mssqlDialect) LockSchemaChangesSQL() string {
	return "DECLARE @liteorm_lock INT; EXEC @liteorm_lock = sp_getapplock @Resource = N'liteorm.schema', @LockMode = 'Exclusive', @LockOwner = 'Transaction'; SELECT CASE WHEN @liteorm_lock >= 0 THEN 1 ELSE 0 END"
}

// UnlockSchemaChangesSQL returns "": the lock ends with its transaction.
func (mssqlDialect) UnlockSchemaChangesSQL() string { return "" }

// --- String literals (dialect.StringLiteralQuoter) ---------------------------

// QuoteStringLiteral writes a string holding a backslash as a hexadecimal
// literal of its UTF-8 bytes: in a quoted literal the backslash is an escape
// character or an ordinary one depending on NO_BACKSLASH_ESCAPES in sql_mode.
func (mysqlDialect) QuoteStringLiteral(s string) string {
	if strings.Contains(s, `\`) {
		return "_utf8mb4 0x" + hex.EncodeToString([]byte(s))
	}
	return sqlLit(s)
}

// QuoteStringLiteral prefixes a string with a non-ASCII character with N: a
// plain literal holds only the characters of the database's code page.
func (mssqlDialect) QuoteStringLiteral(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return r >= 0x80 }) {
		return "N" + sqlLit(s)
	}
	return sqlLit(s)
}
