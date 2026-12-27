package sqlgen

import (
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

// lockName is the SQL for the name of the lock on what, which holds the connected
// database, since GET_LOCK names are server-wide; the hash keeps it within the 64
// characters allowed. Programs exclude each other only under the same name, so a
// server that has MD5 keeps the name it always had.
func (d mysqlDialect) lockName(what string) string {
	hash := "MD5(COALESCE(DATABASE(), ''))"
	if d.NoMD5 {
		hash = "LEFT(SHA2(COALESCE(DATABASE(), ''), 256), 32)"
	}
	return "CONCAT('liteorm." + what + ".', " + hash + ")"
}

// LockSchemaChangesSQL takes a named lock held by the connection, waiting up to
// a year: MySQL and MariaDB disagree on what a negative timeout means.
func (d mysqlDialect) LockSchemaChangesSQL() string {
	return "SELECT COALESCE(GET_LOCK(" + d.lockName("schema") + ", 31536000), 0)"
}

// UnlockSchemaChangesSQL releases the connection's named lock.
func (d mysqlDialect) UnlockSchemaChangesSQL() string {
	return "DO RELEASE_LOCK(" + d.lockName("schema") + ")"
}

// LockSchemaChangesSQL takes a transaction-owned application lock, which is
// local to the connected database. It waits as long as the session's
// LOCK_TIMEOUT allows; sp_getapplock reports a failure in its return code only.
func (mssqlDialect) LockSchemaChangesSQL() string {
	return "DECLARE @liteorm_lock INT; EXEC @liteorm_lock = sp_getapplock @Resource = N'liteorm.schema', @LockMode = 'Exclusive', @LockOwner = 'Transaction'; SELECT CASE WHEN @liteorm_lock >= 0 THEN 1 ELSE 0 END"
}

// UnlockSchemaChangesSQL returns "": the lock ends with its transaction.
func (mssqlDialect) UnlockSchemaChangesSQL() string { return "" }

// --- Migration locks (dialect.MigrationLocker) -------------------------------

// postgresMigrationLock is the key of the advisory lock, "migratns" in ASCII.
const postgresMigrationLock = "7883946363647716979"

// TryLockMigrationsSQL takes an advisory lock of the transaction or the session. The
// two exclude each other.
func (postgresDialect) TryLockMigrationsSQL(inTx bool) string {
	f := "pg_try_advisory_lock"
	if inTx {
		f = "pg_try_advisory_xact_lock"
	}
	return "SELECT CASE WHEN " + f + "(" + postgresMigrationLock + ") THEN 1 ELSE 0 END"
}

// UnlockMigrationsSQL releases the session's advisory lock.
func (postgresDialect) UnlockMigrationsSQL() string {
	return "SELECT pg_advisory_unlock(" + postgresMigrationLock + ")"
}

// TryLockMigrationsSQL takes a named lock, which always belongs to the connection.
func (d mysqlDialect) TryLockMigrationsSQL(bool) string {
	return "SELECT COALESCE(GET_LOCK(" + d.lockName("migrate") + ", 0), 0)"
}

// UnlockMigrationsSQL releases the connection's named lock.
func (d mysqlDialect) UnlockMigrationsSQL() string {
	return "DO RELEASE_LOCK(" + d.lockName("migrate") + ")"
}

// TryLockMigrationsSQL takes an application lock of the transaction or the session.
func (mssqlDialect) TryLockMigrationsSQL(inTx bool) string {
	owner := "Session"
	if inTx {
		owner = "Transaction"
	}
	return "DECLARE @liteorm_lock INT; EXEC @liteorm_lock = sp_getapplock @Resource = N'liteorm.migrate', @LockMode = 'Exclusive', @LockOwner = '" + owner + "', @LockTimeout = 0; SELECT CASE WHEN @liteorm_lock >= 0 THEN 1 ELSE 0 END"
}

// UnlockMigrationsSQL releases the session's application lock.
func (mssqlDialect) UnlockMigrationsSQL() string {
	return "EXEC sp_releaseapplock @Resource = N'liteorm.migrate', @LockOwner = 'Session'"
}

// --- String literals (dialect.StringLiteralQuoter) ---------------------------

// QuoteStringLiteral writes a string holding a backslash as an escape string,
// E'…': in a plain literal the backslash is an ordinary character or an escape
// character depending on standard_conforming_strings.
func (postgresDialect) QuoteStringLiteral(s string) string { return pgLit(s) }

// QuoteStringLiteral writes a string holding a backslash as a hexadecimal
// literal of its UTF-8 bytes: in a quoted literal the backslash is an escape
// character or an ordinary one depending on NO_BACKSLASH_ESCAPES in sql_mode.
func (mysqlDialect) QuoteStringLiteral(s string) string { return mysqlLit(s) }

// QuoteStringLiteral prefixes a string with a non-ASCII character with N: a
// plain literal holds only the characters of the database's code page.
func (mssqlDialect) QuoteStringLiteral(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return r >= 0x80 }) {
		return "N" + sqlLit(s)
	}
	return sqlLit(s)
}

// --- Identifier length (dialect.IdentifierLimiter) ---------------------------

// MaxIdentifierBytes is Postgres's own limit: it cuts a longer identifier without
// an error, so two that differ past it become one.
func (postgresDialect) MaxIdentifierBytes() int { return 63 }

// --- Indexes foreign keys reference (dialect.ReferencedIndexIntrospector) ----

// ReferencedIndexesQuery pairs each foreign key of the database with the unique,
// full indexes of table whose columns are exactly the referenced ones, in any
// order, which is what SQLite looks for when it checks the key. SQLite reports no
// foreign-key names. A key that names no referenced columns references the
// primary key.
func (sqliteDialect) ReferencedIndexesQuery(table string) string {
	t := sqlLit(table)
	fkCols := "SELECT lower(k.\"to\") FROM pragma_foreign_key_list(m.name) k WHERE k.id = fk.id"
	fkCount := "(SELECT count(*) FROM pragma_foreign_key_list(m.name) k WHERE k.id = fk.id)"
	return `SELECT il.name AS idx,
	'(' || (SELECT group_concat("from", ', ') FROM (SELECT k."from" FROM pragma_foreign_key_list(m.name) k WHERE k.id = fk.id ORDER BY k.seq)) || ')' AS name,
	m.name AS tbl, n."to" AS col, 0 AS blocks
FROM sqlite_master m
JOIN pragma_foreign_key_list(m.name) fk ON fk.seq = 0 AND fk."to" IS NOT NULL
JOIN pragma_foreign_key_list(m.name) n ON n.id = fk.id
JOIN pragma_index_list(` + t + `) il ON il."unique" = 1 AND il.partial = 0
WHERE m.type = 'table' AND lower(fk."table") = lower(` + t + `)
	AND (SELECT count(*) FROM pragma_index_info(il.name)) = ` + fkCount + `
	AND NOT EXISTS (SELECT 1 FROM pragma_index_info(il.name) x WHERE x.name IS NULL OR lower(x.name) NOT IN (` + fkCols + `))
	AND NOT ((SELECT count(*) FROM pragma_table_info(` + t + `) c WHERE c.pk > 0) = ` + fkCount + `
		AND NOT EXISTS (SELECT 1 FROM pragma_table_info(` + t + `) c WHERE c.pk > 0 AND lower(c.name) NOT IN (` + fkCols + `)))
ORDER BY m.name, fk.id, il.name, n.seq`
}

// ReferencedIndexesQuery reads the index each foreign key depends on, conindid. A
// foreign key a partition inherits is its parent's, so it is not listed again.
func (postgresDialect) ReferencedIndexesQuery(table string) string {
	return `SELECT i.relname::text AS idx, c.conname::text AS name,
	CASE WHEN pg_table_is_visible(r.oid) THEN r.relname::text ELSE n.nspname || '.' || r.relname END AS tbl, NULL::text AS col, 0 AS blocks
FROM pg_constraint c
JOIN pg_index ix ON ix.indexrelid = c.conindid AND NOT ix.indisprimary
JOIN pg_class i ON i.oid = ix.indexrelid
JOIN pg_class r ON r.oid = c.conrelid
JOIN pg_namespace n ON n.oid = r.relnamespace
WHERE c.contype = 'f' AND c.conislocal AND c.confrelid = to_regclass(quote_ident(` + pgLit(table) + `))
ORDER BY 3, 2`
}

// ReferencedIndexesQuery lists, for each foreign key that references table, the
// unique indexes whose columns are exactly the referenced ones, in the same order.
// InnoDB binds a foreign key to no index in particular: any of them serves it. A
// foreign key without one (a server setting may allow that) is served by the
// indexes led by the referenced columns, and each foreign key of table itself by
// those led by its referencing columns. While the session has
// restrict_fk_on_non_standard_key on, the server refuses every ALTER TABLE and
// CREATE INDEX of a table referenced without a unique index, except one that adds
// it. A server without functional indexes has no such setting.
func (d mysqlDialect) ReferencedIndexesQuery(table string) string {
	t := mysqlLit(table)
	// served pairs each foreign key that where selects with the indexes of table
	// led by its columns col, each whole, that having keeps.
	served := func(where, col, having string) string {
		return `SELECT k.table_schema AS fk_schema, k.table_name AS fk_table, k.constraint_name AS fk, s.index_name AS idx
		FROM information_schema.key_column_usage k
		JOIN information_schema.statistics s ON s.table_schema = DATABASE() AND s.table_name = ` + t + `
		WHERE ` + where + `
		GROUP BY k.table_schema, k.table_name, k.constraint_name, s.index_name
		HAVING COUNT(DISTINCT k.ordinal_position) = SUM(CASE WHEN s.seq_in_index = k.ordinal_position AND s.column_name = ` + col + ` AND s.sub_part IS NULL THEN 1 ELSE 0 END)` + having
	}
	const (
		unique  = " AND MIN(s.non_unique) = 0 AND COUNT(DISTINCT s.seq_in_index) = COUNT(DISTINCT k.ordinal_position)"
		same    = "e.fk_schema = v.fk_schema AND e.fk_table = v.fk_table AND e.fk = v.fk"
		columns = "\n\tJOIN information_schema.key_column_usage k ON k.table_schema = v.fk_schema AND k.table_name = v.fk_table AND k.constraint_name = v.fk"
	)
	parent := "k.referenced_table_schema = DATABASE() AND k.referenced_table_name = " + t
	own := "k.table_schema = DATABASE() AND k.table_name = " + t + " AND k.referenced_table_name IS NOT NULL"
	exact := served(parent, "k.referenced_column_name", unique)
	noExact := "NOT EXISTS (SELECT 1 FROM (" + exact + ") e WHERE " + same + ")"
	blocks := "0"
	if !d.NoFunctionalIndexes {
		blocks = "CASE WHEN " + noExact + ` AND EXISTS (SELECT 1 FROM performance_schema.session_variables
			WHERE variable_name = 'restrict_fk_on_non_standard_key' AND variable_value = 'ON') THEN 1 ELSE 0 END`
	}
	return `SELECT r.idx AS idx, r.name AS name, r.tbl AS tbl, r.col AS col, r.blocks AS blocks
FROM (
	SELECT v.idx AS idx, v.fk AS name, CASE WHEN k.table_schema = DATABASE() THEN k.table_name ELSE CONCAT(k.table_schema, '.', k.table_name) END AS tbl,
		k.referenced_column_name AS col, k.ordinal_position AS pos, ` + blocks + ` AS blocks
	FROM (` + served(parent, "k.referenced_column_name", "") + `) v` + columns + `
	WHERE EXISTS (SELECT 1 FROM (` + exact + `) e WHERE ` + same + ` AND e.idx = v.idx)
		OR ` + noExact + `
	UNION ALL
	SELECT v.idx, v.fk, NULL, k.column_name, k.ordinal_position, 0
	FROM (` + served(own, "k.column_name", "") + `) v` + columns + `
) r
ORDER BY r.tbl, r.name, r.idx, r.pos`
}

// ReferencedIndexesQuery reads the index each foreign key is bound to,
// key_index_id.
func (mssqlDialect) ReferencedIndexesQuery(table string) string {
	return `SELECT i.name AS idx, fk.name AS name,
	CASE WHEN r.schema_id = SCHEMA_ID() THEN r.name ELSE SCHEMA_NAME(r.schema_id) + '.' + r.name END AS tbl, CAST(NULL AS NVARCHAR(1)) AS col, 0 AS blocks
FROM sys.foreign_keys fk
JOIN sys.indexes i ON i.object_id = fk.referenced_object_id AND i.index_id = fk.key_index_id AND i.is_primary_key = 0
JOIN sys.tables r ON r.object_id = fk.parent_object_id
WHERE fk.referenced_object_id = OBJECT_ID(` + mssqlObject(table) + `)
ORDER BY 3, 2`
}
