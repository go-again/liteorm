# Backends

LiteORM ships four backends. The query and orm front-ends are portable across all of them; what differs is how you open each one, its DSN shape, which optional SQL capabilities it advertises, and [a few behaviors](#differences-to-plan-for) that come from the server itself. Each backend lives in its own `liteorm.org/dialect/...` package and returns a `*liteorm.DB` carrying the matching dialect.

## Opening each backend

### SQLite

The SQLite backend wraps the pure-Go driver gosqlite.org — no cgo. `Open` applies a production pragma preset (WAL, a busy timeout, foreign keys on) and begins read-write transactions with `BEGIN IMMEDIATE`.

```go
import "liteorm.org/dialect/sqlite"

db, err := sqlite.Open(ctx, "app.db") // a path, a file: URI, ":memory:", or a quicsql:// URL

// The other entry points return the same (*liteorm.DB, error):
//   sqlite.OpenEncrypted(ctx, "secret.db", key) // 32-byte key, Adiantum at rest
//   sqlite.OpenConfig(ctx, cfg)                 // full gosqlite.Config: custom VFS, pragmas, pooling
```

The DSN is a filesystem path, a `file:` URI (`file:app.db?mode=ro`, whose query parameters configure the driver; see [connecting](../guides/connecting.md#sqlite)), or `:memory:` for an in-memory database shared by the handle's connections; a DSN that starts with a URL scheme other than `file` (such as `quicsql://host:7777/app`) opens a remote server instead (below). SQLite is the only backend with the advanced search and changeset extensions — see [SQLite search](../guides/sqlite-search.md) and [SQLite changesets](../guides/sqlite-changeset.md).

**Remote (quicSQL).** The same SQLite dialect can target a remote server — [quicSQL](https://quicsql.net) — through a `quicsql://` DSN or `sqlite.WrapDB`, with the identical capability set below. Which search, large-object and changeset calls work remotely: see [Remote feature scope](../guides/quicsql.md#remote-feature-scope).

**At-rest encryption.** `sqlite.OpenEncrypted(ctx, path, key)` opens a database whose file is ciphertext; see [Encryption](../guides/encryption.md#opening).

### Postgres

The Postgres backend runs over the native pgx API (pgxpool), giving the binary protocol scan path and native fast paths.

```go
import "liteorm.org/dialect/postgres"

db, err := postgres.Open(ctx, "postgres://user:pass@host:5432/dbname?sslmode=verify-full")
```

The DSN is a libpq connection string or URL, as accepted by pgx. The server examples on this page turn on verified TLS for a remote server (`sslmode=verify-full`, `tls=true`, `encrypt=true`); see [Encryption in transit](../guides/security.md#encryption-in-transit) for each driver's default. Like every server backend, `Open` connects before returning, so an unreachable server or a bad DSN is an error from `Open`. See [Postgres features](../guides/postgres.md) for LISTEN/NOTIFY, JSONB, arrays, and bulk insert. `Close` waits for every connection taken from the pool; see [closing the pool](../guides/postgres.md#closing-the-pool).

### MySQL

The MySQL backend runs over go-sql-driver/mysql via `database/sql`.

```go
import "liteorm.org/dialect/mysql"

db, err := mysql.Open(ctx, "user:pass@tcp(host:3306)/dbname?tls=true")
```

The DSN is the go-sql-driver/mysql format. `Open` always turns on `clientFoundRows` (overriding `clientFoundRows=false`), so rows affected counts the rows a write matched, including rows rewritten with their current values, as on every other backend. It also always turns on `parseTime` (overriding `parseTime=false`), so `DATETIME` and `TIMESTAMP` columns scan into `time.Time`. The driver's `loc` option (UTC by default) is the zone times are written and read in; keep UTC so the stored wall clock is the instant. The zero `time.Time` is stored as `0001-01-01 00:00:00` and reads back as the zero time, as on the other backends.

`mysql.OpenConfig` takes the driver's `*mysql.Config` instead of a DSN. The same package opens MariaDB; see [MariaDB](#mariadb).

**Server versions.** The oldest servers LiteORM supports are MySQL 8.0 and MariaDB 10.11, as those are the oldest its driver supports. The live tests run on a current release of each, on these two, on MySQL 8.4, and on the newest MySQL innovation release.

### SQL Server

The SQL Server backend runs over microsoft/go-mssqldb via `database/sql`.

```go
import "liteorm.org/dialect/mssql"

db, err := mssql.Open(ctx, "sqlserver://user:pass@host:1433?database=dbname&encrypt=true")
```

The DSN is the go-mssqldb format: a `sqlserver://` URL or the ADO-style `server=…;user id=…;password=…;database=…` form. `mssql.OpenConfig` takes a `mssql.Config` with the host, the login and the CAs to trust instead, always encrypted and verified, and `mssql.OpenConnector` a connector of the driver, for a login by access token (see [opening from a driver configuration](../guides/connecting.md#opening-from-a-driver-configuration)), and `mssql.WithLocation` names the zone of a database whose zone-less columns hold local time.

## Capability matrix

Each dialect advertises optional capabilities as feature flags the query builder consults. The table below summarizes what each backend supports. The MySQL column holds for MariaDB too, except where a row or [MariaDB](#mariadb) says otherwise.

| Capability | Flag | SQLite | Postgres | MySQL | SQL Server |
| --- | --- | --- | --- | --- | --- |
| Upsert clause | `FeatInsertOnConflict` / `FeatOnDuplicateKey` / `FeatMerge` | `ON CONFLICT` | `ON CONFLICT` | `ON DUPLICATE KEY` | `MERGE` |
| Condition for the update of an upsert ([`Filter`](../guides/query-writing.md#update-the-row-only-on-a-condition)) | `FeatInsertOnConflict` / `FeatMerge` | `DO UPDATE … WHERE` | `DO UPDATE … WHERE` | — | `WHEN MATCHED AND` |
| The assignments of a statement run one after another (the builder puts one that is given a column to read before the assignment of that column) | `FeatSequentialSet` | — | — | yes | — |
| Insert/update output | `FeatReturning` / `FeatOutput` | `RETURNING` | `RETURNING` | — | `OUTPUT` |
| Old row from an update (`ReturningChanges`) | `FeatReturningOld` | — | 18+ | — | yes |
| `LastInsertId` | `FeatLastInsertID` | yes | — (use `RETURNING`) | yes | — (use `OUTPUT`) |
| Common table expressions | `FeatCTE` | yes | yes | yes | yes |
| `WITH RECURSIVE` keyword | `FeatRecursiveKeyword` | yes | yes | yes | — (plain `WITH`) |
| Native JSON column | `FeatJSON` | yes | yes | yes | — |
| JSON path extraction (`->`, `->>`) | `FeatJSONPath` | yes | yes | — | — |
| A `$…` JSON key is read as a path (the builder quotes it) | `FeatJSONKeyIsPath` | yes | — | — | — |
| JSONB containment (`@>`, `<@`) | `FeatJSONB` | — | yes | — | — |
| Array column + operators | `FeatArray` | — | yes | — | — |
| Identity / autoincrement | `FeatIdentity` | `AUTOINCREMENT` (not flagged) | `SERIAL`/`IDENTITY` | `AUTO_INCREMENT` | `IDENTITY` |
| `OFFSET`/`FETCH` pagination | `FeatOffsetFetch` | — (`LIMIT`/`OFFSET`) | — (`LIMIT`/`OFFSET`) | — (`LIMIT`/`OFFSET`) | yes |
| `OFFSET` needs a `LIMIT` (an offset alone renders the largest `LIMIT`) | `FeatOffsetRequiresLimit` | yes | — | yes | — |
| `NULLS FIRST` / `NULLS LAST` in `ORDER BY` | `FeatNullsOrder` | yes | yes | — | — |
| NULL sorts as the largest value by default (the builder reverses it) | `FeatNullsSortHigh` | — | yes | — | — |
| `AVG`/`SUM` compute in the column's type (the builder casts the argument) | `FeatAggregateInColumnType` | — | — | — | yes |
| `AVG` of integers is a rounded decimal (the builder computes it in double precision) | `FeatIntegerAvgIsDecimal` | — | — | yes | — |
| `COUNT` is 32-bit (the builder renders `COUNT_BIG`) | `FeatCountBig` | — | — | — | yes |
| Row locking (`ForUpdate`, `ForNoKeyUpdate`, `ForShare`, `ForKeyShare`, `NoWait`) | `FeatRowLocking` | — | yes | yes | yes |
| A row lock is a table hint, on one table | `FeatRowLockHint` | — | — | — | yes |
| Row lock on a whole `UNION` compound | `FeatCompoundRowLock` | — | — | yes | yes |
| A shared row lock is spelled `LOCK IN SHARE MODE` | `FeatLockInShareMode` | — | — | MariaDB | — |
| Row locks on the row but its key, `FOR NO KEY UPDATE` and `FOR KEY SHARE` (elsewhere `ForNoKeyUpdate` is `ForUpdate` and `ForKeyShare` is `ForShare`) | `FeatNoKeyUpdate` | — | yes | — | — |
| `DISTINCT ON` | `FeatDistinctOn` | — | yes | — | — |
| `INTERSECT` / `EXCEPT` | `FeatIntersectExcept` | yes | yes | — | yes |
| `INTERSECT` applies before an earlier `UNION` or `EXCEPT` (the builder adds parentheses, so a chain goes from left to right) | `FeatIntersectBindsTighter` | — | yes | — | yes |
| `LATERAL` join | `FeatLateral` | — | yes | — | — |
| `FULL JOIN` (`FullJoin`, `query.FullJoin`) | `FeatFullJoin` | yes | yes | — | yes |
| `UPDATE … FROM` | `FeatUpdateFrom` | yes | yes | — | yes |
| `MATCH` (FTS5 and other virtual tables) | `FeatMatch` | yes | — | — | — |
| `GLOB` and RE2 `REGEXP` (`sqlite.Regexp`) | `FeatRegexp` | yes | — | — | — |
| Transactional DDL (schema changes roll back with the transaction) | `FeatTransactionalDDL` | yes | yes | — (implicit commit) | yes |
| Partial index (`WHERE`) | `FeatPartialIndex` | yes | yes | — | yes |
| Functional index key parts | `FeatFunctionalIndex` | yes | yes | 8.0.13+ (not MariaDB) | — |
| A unique index admits one NULL only | `FeatUniqueNullsNotDistinct` | — | — | — | yes |
| Backslash escapes in `'…'` and `"…"` strings (`?` markers, migration scripts) | `FeatBackslashEscapes` | — | — | yes, unless `sql_mode` has `NO_BACKSLASH_ESCAPES` | — |
| A selected column is taken for the one in `ORDER BY` beside [a subquery of the same table](../guides/query-joins.md#a-table-joined-with-a-subquery-of-itself) (the builder gives it an alias) | `FeatSelectItemShadowsColumn` | — | — | yes (not MariaDB) | — |
| `SET IDENTITY_INSERT` around an insert that [sets the auto-increment key](../guides/conventions.md#setting-the-key-of-a-new-row) (elsewhere a plain value) | `FeatIdentityInsert` | — | — | — | yes |
| `SNAPSHOT` isolation (`liteorm.IsoSnapshot`) | `FeatSnapshotIsolation` | — | — | — | yes |
| `INSERT … DEFAULT VALUES` (a model with only an auto-increment key) | `FeatInsertDefaultValues` | yes | yes | — (`() VALUES ()`) | yes |
| Migration scripts: `#` line comments | `FeatHashComment` | — | — (an operator) | yes | — |
| Migration scripts: `/*! … */` executable comments | `FeatExecutableComment` | — | — | yes | — |
| Migration scripts: `/*M! … */` executable comments | `FeatMariaDBExecutableComment` | — | — | MariaDB only | — |
| Migration scripts: nested block comments | `FeatNestedComment` | — | yes | — | yes |
| Migration scripts: `[name]` identifiers | `FeatBracketQuote` | yes | — (array subscripts) | — | yes |
| Migration scripts: `GO` batch separators | `FeatBatchSeparator` | — | — | — | yes |
| `LISTEN`/`NOTIFY` | — | — | yes | — | — |

How each backend writes schema statements is in the `dialect.SchemaRules` of its dialect. Auto-migrate, generated migrations and the migration runner go by them:

| Schema rule | Field | SQLite | Postgres | MySQL | SQL Server |
| --- | --- | --- | --- | --- | --- |
| `CREATE TABLE IF NOT EXISTS` | `CreateTableIfNotExists` | yes | yes | yes | — |
| [Prefix lengths](../guides/indexes-constraints.md#prefix-lengths) in an index (`length=n`, ignored elsewhere) | `IndexPrefixLength` | — | — | yes | — |
| `DROP INDEX … ON <table>` | `DropIndexOnTable` | — | — | yes | yes |
| `ALTER TABLE … DROP`/`ADD CONSTRAINT` for UNIQUE constraints | `AlterUniqueConstraint` | — (rebuild) | yes | — (unique index) | yes |
| Several index changes in one `ALTER TABLE` | `AlterTableIndexes` | — | — | yes | — |
| Unquoted identifiers fold case, quoted ones don't | `FoldsUnquotedIdentifiers` | — | yes | — | — |
| `E'…'` strings in an index predicate | `EscapeString` | — | yes | — | — |
| `ADD COLUMN` keyword | `AddColumnKeyword` | yes | yes | yes | — (`ADD`) |
| Autoincrement after `PRIMARY KEY` | `AutoIncrementAfterPrimaryKey` | yes | — | — | — |
| A primary key can hold NULL (`AutoMigrate` says `NOT NULL` for a key that isn't `INTEGER`) | `NullablePrimaryKey` | yes | — | — | — |
| [Foreign key action](../guides/indexes-constraints.md#what-happens-to-the-referring-rows) `restrict` | `ForeignKeyRestrict` | yes | yes | yes | — |
| Foreign key action `set default` | `ForeignKeySetDefault` | yes | yes | — | yes |
| Case-insensitive table names | `CaseInsensitiveTableNames` | yes | — | — | yes |

A few notes on reading this table:

- **Upsert** — every backend supports an upsert, but the SQL differs: `ON CONFLICT ... DO UPDATE` (SQLite, Postgres), `ON DUPLICATE KEY UPDATE` (MySQL), `MERGE` (SQL Server). The query builder emits the right one, and names the existing and the proposed row of an [assignment](../guides/query-writing.md#upsert) as each spells it. The `MERGE` carries a `HOLDLOCK` hint on its target, so concurrent upserts of the same key wait for each other rather than both inserting and one failing with a unique violation.
- **Output** — `RETURNING` (SQLite, Postgres) and `OUTPUT` (SQL Server) let an insert, update or delete return rows; MySQL has neither and uses `LastInsertId` for generated keys. On SQL Server every statement that returns rows (an insert reading generated keys back, and `Update`/`Delete` `Returning`) routes `OUTPUT … INTO` a table variable and selects it, so it also works on a table with triggers.
- **Recursive CTEs** — every backend runs them; `FeatRecursiveKeyword` only says whether the `RECURSIVE` keyword is spelled, and the builder omits it on SQL Server.
- **JSON vs JSONB** — a native JSON column (`FeatJSON`) is broader than the JSON operators. Key extraction with `->` / `->>` and a bound key (`FeatJSONPath`, behind `query.JSON(...).Key(...)` comparisons) runs on SQLite and Postgres; MySQL's `->>` takes a `'$.path'` literal instead and SQL Server has no such operator, so the comparison is rejected at build time there. The `@>` / `<@` containment operators (`FeatJSONB`) are Postgres-only.
- **Row locking** — `FOR UPDATE`/`FOR SHARE` (with optional `SKIP LOCKED`/`NOWAIT`) on Postgres and MySQL, and table hints on SQL Server, where a lock covers one table; SQLite has no row locks. On a `UNION` compound MySQL and SQL Server take a lock (`FeatCompoundRowLock`); see [pessimistic locking](../guides/concurrency.md#pessimistic-locking) for the Postgres form and for what differs on SQL Server.
- **Partial and functional indexes** (`FeatPartialIndex`, `FeatFunctionalIndex`) — a soft-delete model's unique index is a partial index where the dialect has them, else a functional one, else (MariaDB, MySQL before 8.0.13, detected by `mysql.Open`) a plain unique index over all rows; see [soft delete](../guides/soft-delete.md#mariadb-and-mysql-before-8013-a-soft-deleted-value-cant-be-reused).
- **INTERSECT / EXCEPT** — SQLite, Postgres, and SQL Server; left off MySQL (supported only since 8.0.31). **LATERAL** and **`DISTINCT ON`** are Postgres-only; **`UPDATE … FROM`** is everywhere except MySQL (which uses `UPDATE … JOIN`).
- **LISTEN/NOTIFY** — Postgres-only; see [Postgres features](../guides/postgres.md).

### MariaDB

`mysql.Open` works with a MariaDB server ([of a supported version](#mysql)): it asks the server what it has, and the dialect advertises that. `Dialect.Name()` is `"mysql"` on both, so test for a feature, not for the name. This is where MariaDB differs from MySQL:

- **No functional indexes** (`FeatFunctionalIndex` is off), and like MySQL no partial ones. A soft-delete model's unique index covers all rows, so [a soft-deleted value can't be reused](../guides/soft-delete.md#mariadb-and-mysql-before-8013-a-soft-deleted-value-cant-be-reused), and an index with a `where:` predicate is refused before any DDL runs.
- **No mix-up of columns beside a subquery of the same table** (`FeatSelectItemShadowsColumn` is off), so the builder adds no alias.
- **No `FOR SHARE`** (`FeatLockInShareMode` is on). `ForShare()` renders `LOCK IN SHARE MODE`, with `SKIP LOCKED` or `NOWAIT` after it as usual.
- **No JSON type.** `JSON` is an alias of `LONGTEXT` with a validity check. A `type:json` field works, and `Diff` counts the `longtext` the catalog reports as the same type; text that isn't valid JSON fails with `liteorm.ErrCheck`.
- **Conflicting updates are refused.** At the default isolation level, with `innodb_snapshot_isolation` on (the default in current releases), changing or locking a row that another transaction changed since your snapshot fails with `liteorm.ErrSerialization`, where MySQL works on the row's latest version. It is retryable, so run read-then-write transactions through [`TransactionRetry`](../guides/transactions.md).
- **Trailing spaces.** The default collation ignores them when it compares text; see [comparing text](#comparing-text).
- **`/*M! … */` comments** (`FeatMariaDBExecutableComment` is on). The [migration runner](../guides/migrations.md) runs the SQL in MariaDB's own `/*M! … */` form as well as in `/*! … */`. MySQL takes the `/*M! … */` form for an ordinary comment, so in a script for both servers it holds what only MariaDB should run.
- **Column defaults.** MariaDB's catalog reports a default as SQL (`'draft'`, `NULL`, `current_timestamp()`), where MySQL reports the value. `orm.IntrospectColumns` returns MySQL's form on both: `draft`, no default, `CURRENT_TIMESTAMP`. A `BINARY` or `VARBINARY` column's default comes back in hex with every byte on both, `0xAB000000` for `BINARY(4) DEFAULT 0xAB`. MySQL's catalog stops at the first zero byte and leaves out the padding, and MariaDB's before 11.7 writes the bytes as text, where a byte that isn't UTF-8 reads as `?`; there such a default is read from the table, in one more query for each table that has one.

MariaDB's own `RETURNING` isn't used: as on MySQL, generated keys come from `LastInsertId`.

## Differences to plan for

The front-ends hide most differences between the backends. The ones below remain, because they come from the server's own comparison rules, types or transactions, or from SQL you write yourself. They matter when one program runs on several backends, or when tests run on SQLite and production doesn't.

### Comparing text

`=`, `IN`, `DISTINCT`, `GROUP BY`, a unique index and `LIKE` (behind `Like`, `Contains`, `HasPrefix` and `HasSuffix`) compare text by the column's collation. LiteORM doesn't set one, so a column gets the database's default. With each server's stock default:

| | SQLite | Postgres | MySQL (`utf8mb4_0900_ai_ci`) | MariaDB (`utf8mb4_uca1400_ai_ci`) | SQL Server (`SQL_Latin1_General_CP1_CI_AS`) |
| --- | --- | --- | --- | --- | --- |
| `'abc' = 'ABC'` | no | no | yes | yes | yes |
| `'abc'` matches `LIKE 'AB%'` | yes (ASCII letters only) | no | yes | yes | yes |
| `'a' = 'ä'` | no | no | yes | yes | no |
| `'abc' = 'abc '` (trailing space) | no | no | no | yes | yes |
| `'' = '😀'` | no | no | no | no | yes |

- **Case and accents.** A unique column that holds `c1` accepts `C1` on SQLite and Postgres and refuses it with `liteorm.ErrUnique` on MySQL, MariaDB and SQL Server. For the same answer everywhere, store the value in one canonical form (lower-case an email address before you write it and before you look it up). To make MySQL, MariaDB or SQL Server compare exactly, give the database or the column a case- and accent-sensitive collation, such as `utf8mb4_0900_as_cs`, `utf8mb4_uca1400_as_cs` or `Latin1_General_100_CS_AS_SC`. For a case-insensitive search on Postgres, compare `LOWER(name)` with a lower-cased value.
- **Emoji on SQL Server.** Under the default collation, characters outside the Basic Multilingual Plane (emoji, some CJK) have no weight: `Eq("😀")` also matches an empty string and every other emoji, `Contains("😀")` matches every row, and a unique index refuses a second emoji-only value. The stored text is intact. Use a collation whose name ends in `_SC`, such as `Latin1_General_100_CI_AS_SC`, for a column that holds such text.
- **Trailing spaces.** SQL Server ignores them in `=` and in a unique index under every collation; trim the value before you write it. MariaDB does so under its default collation; one with `nopad` in its name, such as `utf8mb4_uca1400_nopad_ai_ci`, counts them.

### Values

- **Invalid UTF-8 and NUL in a string.** Postgres and MySQL refuse a string that is not valid UTF-8, SQL Server stores U+FFFD in place of the bad bytes without an error, and SQLite stores the bytes as they are. Postgres also refuses a string holding a NUL byte, which the others store. Check untrusted text with `utf8.ValidString`, and keep arbitrary bytes in a `[]byte` field.
- **Decimals on SQLite.** SQLite has no exact decimal type. A `string` field on a column declared `decimal` or `numeric` is stored there as a number: `12345678901234.1234` reads back as `1.2345678901234123e+13`, `1e3` as `1000`, and text that isn't a number is stored without an error. The other backends keep the digits, round to the declared scale, pad to it (`1.5` reads back as `1.5000` in a `decimal(20,4)` column) and refuse text that isn't a number. For exact amounts on every backend, store an integer count of the smallest unit in an `int64` field; to keep the digits as written on SQLite, declare the column `text`, which then compares as text.
- **Values longer than their column.** A string longer than the column's `size` (255 when no `size` is given, no limit for the text of a codec), or a `[]byte` longer than the `size` of its field, is an error on MySQL and SQL Server; SQLite and Postgres create a `TEXT`, `BLOB` or `BYTEA` column, which has no limit. A MySQL or MariaDB session without strict SQL mode cuts the value off and stores the rest without an error. The error is the driver's own and matches no LiteORM sentinel, so check the length before you write, or declare `size:max`.

### Transactions

- **After a failed statement.** On Postgres any error aborts the transaction: every later statement fails with SQLSTATE `25P02`, and `Commit` returns an error and rolls back. SQL Server does the same after some errors, such as text that doesn't convert to the column's type, and lets the transaction continue after a constraint violation. On SQLite and MySQL a constraint violation undoes only its own statement. Return the error from the transaction, or run a statement that may fail in a [savepoint](../guides/transactions.md#nested-transactions-are-savepoints), whose rollback leaves the transaction usable after a constraint violation on every backend. Some errors [end the whole transaction](../guides/transactions.md#when-the-database-ends-the-transaction), such as a canceled write on SQLite and a deadlock on MySQL.

### Writes and raw SQL

- **An upsert that changes nothing.** When the conflicting row already holds the values an `Upsert` writes, SQLite, Postgres and SQL Server read its key back into the model and MySQL leaves the model's key as it was. Look the row up by its unique column when you need its key.
- **`CreateIfAbsent`, `InsertIfAbsent` and their bulk forms.** A conflict on a unique column you didn't name is `ErrUnique` on SQLite, Postgres and SQL Server, and `false`, or a row not counted, on MySQL and MariaDB, whose statement can't name a constraint. SQL Server needs the columns; without them the others take any unique constraint. Callers at the same time can end in a [deadlock](../guides/crud.md#save-upsert-and-find-or-create), most of all on SQL Server, as those of `Upsert` can.
- **A row twice in one bulk upsert.** When two rows of an `UpsertMany`, `InsertManyIfAbsent` or `CreateManyIfAbsent`, or of the source of an `InsertFrom` that updates on a conflict, have the same values in the conflict columns, SQLite and MySQL apply them in turn. Postgres returns an error unless the upsert is a `DoNothing`. SQL Server returns one too, and also for a `DoNothing` when the row is new, except in an `InsertFrom`, which inserts the first of them everywhere. Its error for a row updated twice [ends the whole transaction](../guides/transactions.md#when-the-database-ends-the-transaction), also around a nested one.
- **`query.InsertFrom` with `OnConflict`.** Postgres and SQLite render `ON CONFLICT`, SQL Server a `MERGE` and MySQL `ON DUPLICATE KEY UPDATE`. MySQL and MariaDB count a row that is left alone like a stored one, so there `Exec` counts in the user variable `@liteorm_rows` and runs two small statements more, on the same connection.
- **Integer division in raw SQL.** In an expression you write (`PluckRaw`, `Raw`, a `Where` fragment), `7 / 2` is `3` on SQLite, Postgres and SQL Server and `3.5` on MySQL. Write `7 / 2.0` for the fraction; MySQL's `7 DIV 2` gives the integer.

### Closing

- **`Close` while connections are in use.** On Postgres `Close` waits until every connection is back in the pool, so an open transaction, unclosed rows or a running `RunPinned` callback blocks it: end them first. An open `Listener` doesn't block it, and goes on until its own `Close`; see [closing the pool](../guides/postgres.md#closing-the-pool). The other backends don't wait, and work in progress can finish. A SQLite database that is in memory, encrypted or a vault can't be released meanwhile, so its `Close` returns an error wrapping `gosqlite.org/vfs.ErrInUse`; call it again once that work has ended.

### Handled for you

These differ between the servers but not through LiteORM:

- **NULLs in `OrderBy`** sort in the same place on every backend; see [where NULLs sort](../guides/query-reading.md#where-nulls-sort). A `RawOrderTerm` keeps the server's order.
- **A `uint64` above `math.MaxInt64`, a NaN and an infinity** are refused before any SQL runs, except the integer for a MySQL or MariaDB field that declares `type:bigint unsigned`; see [column types](dialects.md#column-types).
- **The zero `time.Time`** is written and read back on MySQL as on the others; see [times](dialects.md#times).

## Writing a backend

A backend is a value that runs SQL plus a dialect that spells it. Implement `liteorm.Querier` over your driver and wrap it with `liteorm.New(q, dialect, opts...)`; the returned `*liteorm.DB` works with both front-ends, and `opts` are the same [options](configuration.md#open-time-options) every `Open` takes.

`Querier` has two methods. `Query` returns `liteorm.Rows` (`Next`, `Scan`, `Columns`, `Values`, `Err`, `Close`) and `Exec` returns a `liteorm.Result` (`RowsAffected`, the number of rows the statement matched). The dialect is a `dialect.Dialect`: identifier quoting, placeholders, column types and the [feature flags](#capability-matrix) that decide which SQL the builder may emit. Introspection for `AutoMigrate` and `Diff`, table renames and locks, column type changes and query plans are optional interfaces of the `dialect` package that the dialect may implement too; a call that can't do without a missing one returns an error matching `liteorm.ErrUnsupported`.

Everything else is an optional interface. LiteORM type-asserts for each one and falls back, or refuses with a sentinel, when it is missing:

| Interface | On | Enables | Without it |
| --- | --- | --- | --- |
| `Beginner` | the `Querier` | `Begin`, `BeginTx`, `Transaction`, `TransactionRetry` and their `Value` forms | `liteorm.ErrNoTransactions` |
| `ConnPinner` | the `Querier` | `DB.RunPinned`, and what needs one connection, such as a migration step outside a transaction | `liteorm.ErrNoConnPinning` |
| `BulkInserter` | the `Querier` | `InsertMany` of `query.Repo` on a `*liteorm.DB` streams its rows, as a `RowSource`, to `CopyFrom` | multi-row `INSERT` statements, as in a transaction on any backend, and as after an error of `CopyFrom` that matches `liteorm.ErrUnsupported` |
| `LastInsertIder` | the `Result` | reading a generated key back where the dialect has `FeatLastInsertID` and neither `RETURNING` nor `OUTPUT` | the model's key stays as it was |
| `StatsProvider` | the `Querier` | `DB.Stats` | `Stats` returns `false` as its second result |
| `Pinger` | the `Querier` | `DB.Ping` | `liteorm.ErrNoPing` |
| `PoolSizer` | the `Querier` | the `WithPool` option, applied inside `New` | a logged warning; the pool keeps its size |
| `io.Closer` | the `Querier` | `DB.Close` | `Close` does nothing |

`RETURNING` and `OUTPUT` need no interface: their rows come through `Query`, and the dialect's flags say which one to write.

Three contracts the front-ends rely on:

- **Errors.** Wrap a constraint, lock or read-only failure with its [sentinel](../guides/errors.md#the-sentinels) and the driver's error both, so `errors.Is` finds the first and `errors.As` the second. For [`liteorm.ViolationOf`](../guides/errors.md#finding-out-which-constraint), put an error into the chain that has a method `Violation() liteorm.Violation`; without one it returns an empty `Violation`.
- **Transactions.** A `Begin` on a `BackendTx` is a savepoint, and a `BackendTx` used after its end returns an error matching `sql.ErrTxDone`. When the context given to `Begin` ends, roll the transaction back; `Rollback` returns once that is done, and `Commit` returns an error matching the context's. When the `COMMIT` was sent and its answer didn't come, return an error matching `liteorm.ErrUnknownResult`; any other error of `Commit` says that nothing is stored. When setting a savepoint or going back to one fails because the database has ended the transaction, or the connection is closed, return an error matching `liteorm.ErrTransactionLost` there and from every later call on the outer `BackendTx`, and send nothing more.
- **Pinned connections.** `RunOnConn` gives its callback a `Querier` that is a `Beginner` too, ends the rows and transactions the callback left open before it gives the connection back, and makes a later use fail with an error matching `sql.ErrConnDone`.

```go
type backend struct{ db *sql.DB }

func (b *backend) Query(ctx context.Context, q string, args ...any) (liteorm.Rows, error) {
	rows, err := b.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, normalize(err) // the sentinel and the driver's error
	}
	return &cursor{rows}, nil // *sql.Rows plus a Values method
}

func (b *backend) Exec(ctx context.Context, q string, args ...any) (liteorm.Result, error) {
	res, err := b.db.ExecContext(ctx, q, args...)
	if err != nil {
		return nil, normalize(err)
	}
	return result{res}, nil // RowsAffected() int64, and LastInsertId() (int64, error)
}

func (b *backend) Close() error { return b.db.Close() }

func Open(db *sql.DB, d dialect.Dialect, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(&backend{db}, d, opts...)
}
```

## See also

- [Dialects reference](dialects.md) — placeholder styles, identifier quoting, and the feature-flag concept.
- [Errors](../guides/errors.md) — each backend's native errors normalized to portable sentinels.
- Full API per package: [`sqlite`](https://pkg.go.dev/liteorm.org/dialect/sqlite), [`postgres`](https://pkg.go.dev/liteorm.org/dialect/postgres), [`mysql`](https://pkg.go.dev/liteorm.org/dialect/mysql), [`mssql`](https://pkg.go.dev/liteorm.org/dialect/mssql).
