# Dialects

A dialect is the contract a backend implements so LiteORM's query builder can emit SQL for it. The contract is deliberately lean — the hot SQL-generation methods only — and optional SQL capabilities are expressed as feature flags rather than growing the interface. Most users never touch a dialect directly; this reference is for those who want to understand the differences the front-ends paper over.

## Placeholder styles

Each dialect writes bind-variable placeholders in its native style. Predicates, `Where` fragments and every other builder fragment carry a plain `?` marker; when a statement is built, one pass over the whole statement rewrites each `?` to the dialect's placeholder for parameter *n*, numbering across subqueries, CTEs and joins. So you write `?` in a builder fragment on every backend.

| Dialect | Placeholder for parameter *n* |
| --- | --- |
| SQLite | `?` |
| MySQL | `?` |
| Postgres | `$1`, `$2`, … |
| SQL Server | `@p1`, `@p2`, … |

Raw SQL is passed to the driver untouched: when you write a whole statement for a backend (`query.Raw`, `Exec`/`Query` on a session, a generated query), use that backend's placeholder style. `query.RawWithMarkers` and `query.ExecWithMarkers` take a whole statement with `?` markers on every backend (see [raw SQL](../guides/query-raw.md#one-statement-for-every-backend)). A slice bound to the marker after an `IN` becomes one parameter per element in either kind of `?` text (see [a list after IN](../guides/query-raw.md#a-list-after-in)).

## Identifier quoting

Identifiers are quoted in the dialect's native style, with embedded quote characters escaped.

| Dialect | Quoting | Default schema |
| --- | --- | --- |
| SQLite | `"name"` | `main` |
| Postgres | `"name"` | `public` |
| MySQL | `` `name` `` | (none) |
| SQL Server | `[name]` | `dbo` |

A table name is quoted as one identifier, so schema-qualified table names (`audit.events` from `TableName()` or passed to `From` or `Table`) are not supported: `audit.events` names a table called `audit.events` in the connection's default schema. To work in another schema, make it the connection's default (Postgres `search_path`, the SQL Server login's default schema, the MySQL database in the DSN).

## Column types

`AutoMigrate` gives each Go field type the column type below; a pointer, `sql.Null[T]` or `sql.NullX` field takes the type of what it holds, and a `type:` tag replaces it (`type:bytes`, `type:string` and `type:uint` name the row of `[]byte`, `string` and `uint`, not a SQL type). A type that implements `driver.Valuer` takes the row of what its `Value` returns, and a type can [name its column](../guides/declaring-models.md#a-type-that-names-its-column) for each database; see [the type of a column](../guides/declaring-models.md#the-type-of-a-column). Any other type (a named string type, say) is text. A struct field without a [codec](../guides/field-codecs.md) or a column name or option in its tag is a relation, not a column, and so is a slice of structs (see [struct fields](../guides/declaring-models.md#struct-fields-column-or-association)). Any other slice (except `[]byte`), a fixed-size array (`[16]byte` included) or a map needs a codec, such as `codec:json`: without one the model is refused with an error naming the field, before any SQL runs, unless the type implements `driver.Valuer` or `sql.Scanner` or the field is skipped with `orm:"-"`. On Postgres a slice or fixed-size array needs no codec: it is a native array column of the type its elements have (`[]string` is `TEXT[]`, `[]int64` is `BIGINT[]`), and a `[16]byte` is a `UUID` column. A `type:` tag such as `type:varchar(20)[]` names another. A byte array of another length, and a slice of a type with a `Value` or `Scan` method that names no column, need the tag or a codec: `AutoMigrate` returns an error that names the field. A `netip.Addr` is an `INET` column there, and a `netip.Prefix` or `net.IPNet` a `CIDR` one; elsewhere they need a codec (see [network-address fields](../guides/postgres.md#network-address-fields)). The driver doesn't read a value into a pointer to a fixed-size array other than `*[16]byte`, so use a slice for a nullable array column.

| Go type | SQLite | Postgres | MySQL | SQL Server |
| --- | --- | --- | --- | --- |
| `string` | `TEXT` | `TEXT` | `VARCHAR(255)` | `NVARCHAR(255)` |
| `bool` | `INTEGER` | `BOOLEAN` | `TINYINT(1)` | `BIT` |
| `int8` … `int32`, `uint8`, `uint16` | `INTEGER` | `INTEGER` | `INT` | `INT` |
| `int`, `int64`, `uint`, `uint32`, `uint64` | `INTEGER` | `BIGINT` | `BIGINT` | `BIGINT` |
| `float32`, `float64` | `REAL` | `DOUBLE PRECISION` | `DOUBLE` | `FLOAT` |
| `[]byte` | `BLOB` | `BYTEA` | `LONGBLOB` | `VARBINARY(MAX)` |
| `time.Time` | `TIMESTAMP` | `TIMESTAMPTZ` | `DATETIME(6)` | `DATETIME2` |

Text of a [codec](../guides/field-codecs.md), or of a slice, map or struct that [turns itself into it](../guides/declaring-models.md#the-type-of-a-column), is `LONGTEXT` and `NVARCHAR(MAX)` outside a key or an index. A `size:` tag sets the length of a MySQL or SQL Server text column, and makes a binary one a `VARBINARY(n)` (see [declaring models](../guides/declaring-models.md#the-tag-grammar)). A `[]byte` key or indexed column needs one there: SQL Server has no index on a `VARBINARY(MAX)`, and MySQL and MariaDB index a `LONGBLOB` only up to a [given length](../guides/indexes-constraints.md#prefix-lengths). An auto-increment key is `BIGSERIAL` on Postgres.

A new column that refers to a key, in a belongs-to or a join table, takes the type the key's column has in the database where that is a narrower or, on MySQL, an unsigned form of the key's type (a parent table with an `INT` key of a `uint32`, a `bigint unsigned` one made by gorm). A column with a foreign key constraint takes the live type of the key whatever it is, since servers refuse a foreign key between columns of different types.

Every integer column LiteORM picks a type for is signed, so a `uint` or `uint64` above `math.MaxInt64` is refused before any SQL runs, with an error matching `liteorm.ErrInvalidArgument`. On MySQL and MariaDB a field that declares its column unsigned (`orm:"n,type:bigint unsigned"`, or `BIGINT ZEROFILL` or `SERIAL`) takes the whole range of a `uint64`: in inserts, updates and upserts, as a key and in the keys of its relations, and in typed predicates and assignments. The column has to be one: a signed column under such a tag refuses the number in strict SQL mode and stores its own largest one, without an error, where strict mode is off; `Diff` reports it. A foreign key declares the type too. An argument of raw SQL is refused whatever it is for, since nothing says which column that is; bind it there as a string. A floating-point NaN or infinity, which only some of the databases can store, is refused everywhere; see [errors](../guides/errors.md#the-sentinels).

A MySQL or MariaDB `BIT(n)` column reads into a `[]byte`, the bits right-aligned in as many bytes as they need. Declare the column on its field, `orm:"flags,type:bit(12)"`, as `gen.FromDB` does: the bytes of an argument are then compared as those bits. Without it the server compares the number of the text they are, so a filter finds no row or the wrong one.

A MySQL or MariaDB `FLOAT` column holds single-precision numbers, and the server compares them with a `float64` as they are: the 0.1 of the column isn't the 0.1 of the program. Declare the column on its field, `orm:"price,type:float"`, as `gen.FromDB` does: a typed predicate or write then takes the closest number the column holds, and `Eq` with a value you read finds its row. An argument of raw SQL goes as it is; give a `float32` there. The column LiteORM makes for a float field is a `DOUBLE`, which has no such difference.

MySQL compares a `JSON` column with a string as with a JSON string, so no document equals its own text. Declare the column on its field, `orm:"doc,type:json"`, as `gen.FromDB` does: a typed predicate (`Eq`, `Ne`, `In`, `NotIn` and the comparisons for order) then compares it with the JSON the value holds, so key order and spaces don't matter, and a value that isn't JSON is an error of the server. In a raw fragment write the cast yourself: `Where("doc = CAST(? AS JSON)", text)`. On MariaDB and SQLite such a column is text and is compared as text. The type `json` of Postgres has no `=`; use `type:jsonb` there.

### Times

Postgres, MySQL and SQL Server store a `time.Time` as an instant with at least microsecond precision, and read it back as that instant: Postgres in the process's local zone (`time.Local`), MySQL and SQL Server in UTC unless the connection names another zone. Postgres's `TIMESTAMPTZ` stores the instant itself; for a `TIMESTAMP` column there see [connecting](../guides/connecting.md#timestamp-columns). MySQL's `DATETIME(6)` and SQL Server's `DATETIME2` have no zone, so the stored wall clock is the instant in UTC: on MySQL because the driver converts every time to its `loc` option, UTC unless the DSN sets another (see [connecting](../guides/connecting.md#mysql)); on SQL Server because LiteORM binds every `time.Time` argument in UTC, which also gives a hand-made `DATETIMEOFFSET` column the offset `+00:00`, or in the zone of [`mssql.WithLocation`](../guides/connecting.md#columns-that-hold-local-time). A filter on a time matches the same instant in any zone. LiteORM's own `autocreatetime` and `autoupdatetime` stamps are UTC on every backend.

The zero `time.Time` round-trips on every backend: it is stored as the instant it is, `0001-01-01 00:00:00` UTC, and reads back with `IsZero` true, distinct from NULL. On MySQL LiteORM binds that value itself, because the driver would send `0000-00-00`, which strict SQL mode refuses. In a MySQL database that already holds `0000-00-00` dates (written with strict mode off), those also read back as the zero time, but a filter on the zero time doesn't match them. A hand-made MySQL `TIMESTAMP` column starts at 1970 and can't hold a zero time; use a nullable field there.

SQLite stores a `time.Time` in its `TIMESTAMP` column as text. LiteORM binds every `time.Time` argument in UTC there too, so the text is the instant's UTC wall clock with nanosecond precision (`2026-03-04 03:06:07.5 +0000 UTC`) and reads back as that instant in UTC. A filter on a time matches the same instant in any zone, and since every stored time has the same zone, comparing the text orders times chronologically. A `file:` URI's `_timezone` parameter makes the driver write and read times in that zone instead. A row written with a non-UTC zone in its text, by a program that bound local times, reads back as its instant, which the offset in the text tells (`+0200 CEST`, `+02:00`), and an equality filter on that instant doesn't match it, as the texts differ. An expression over a time column, such as `max(at)`, has no type in SQLite, and is read into a `time.Time` as the column itself is; only a text without an offset, read over a vault or a remote handle, is refused there, since its zone isn't known. Rewrite such rows with the value read back to store them in UTC; [Times in a SQLite database](../guides/from-gorm.md#times-in-a-sqlite-database) shows how, for a database gorm wrote.

A field that declares `type:date` holds the date alone in SQLite: the one the time shows in Go, or in the zone of its `tz:` option, as text (`2026-03-04`), which SQLite's own functions such as `date()` and other programs read. It reads back as midnight UTC of that day, and typed predicates compare by the date too. In a raw fragment write the date yourself: `Where("day = ?", t.Format(time.DateOnly))`. A row that another program, or an untyped field, wrote with a time of day is not found by such a filter; this cuts the time off: `UPDATE events SET day = substr(day, 1, 10) WHERE length(day) > 10`.

A field with a [`tz:` option](../guides/declaring-models.md#a-column-in-another-time-zone) keeps its column in local time of the zone it names instead: `TIMESTAMP` on Postgres, and `DATETIME(6)`, `DATETIME2` or SQLite's `TIMESTAMP` holding that zone's date and time of day. In SQLite the text has no zone (`2026-07-01 22:30:00`), whatever format the URI's `_time_format` sets for other times. Where the zone the database is read in (MySQL's `loc`, SQLite's `_timezone`) skips an hour in spring, a local time of another zone that falls in that hour reads back an hour off, because the driver converts it first; with the default UTC no hour is skipped.

#### Declared types on SQL Server

By default a `time.Time` is sent to SQL Server as a `DATETIMEOFFSET` and a string as `NVARCHAR`. A hand-made `DATETIME` column keeps time in steps of 1/300 second, and SQL Server compares it with the wider type at the wider precision, so a time read from the column (`.123`) doesn't equal the stored one (`.1233333`). A string sent as `NVARCHAR` compares correctly with a `VARCHAR` column but can keep SQL Server from seeking its index. Declare the column's type on the field, `orm:"updated_at,type:datetime"` or `orm:"code,type:varchar(20)"`, and LiteORM sends the value as that type in inserts, updates, upserts, typed predicates and lookups by primary key: a time in a `DATETIME` or `SMALLDATETIME` column is sent as `DATETIME`, so the value read back matches in `Eq`, a range filter or an optimistic lock, and a string in a `VARCHAR`, `CHAR` or `TEXT` column is sent as `VARCHAR`. Associations do the same for the keys they bind, in a join table as in the models' own. A string with a character outside ASCII is still sent as `NVARCHAR`, which keeps every character the column's code page has, and a time outside the years `DATETIME` holds (1753 to 9999) as `DATETIMEOFFSET`, which such a column refuses to store. [`gen.FromDB`](../guides/codegen.md#column-types-and-indexes) writes these tags for you, as it does for every column that LiteORM would give another type.

Three more types take their values as they are declared:

| Declared type | A `time.Time` is sent as |
| --- | --- |
| `date` | its date, a `DATE` |
| `time`, `time(n)` | its time of day, a `TIME` |
| `datetimeoffset`, `datetimeoffset(n)` | the instant, also in a comparison under [`mssql.WithLocation`](../guides/connecting.md#columns-that-hold-local-time) |

The date and the time of day are those in UTC, or in the zone of `WithLocation`. Declare them for every `DATE` and `TIME` column a query filters on: SQL Server refuses to compare a `TIME` column with a value that has a date, and compares a `DATE` column with midnight of its day, which a time later that day never equals. A `TIME(n)` column with fewer than seven fraction digits rounds what it stores, so filter it by the value read back.

A raw fragment (`Where("updated_at = ?", t)`, `ToRaw`, `query.Raw`) doesn't know which column its argument meets. Pass a type that says so: `mssql.DateTime1(t)`, `mssql.DateTimeOffset(t)` or `mssql.VarChar(s)`, from `github.com/microsoft/go-mssqldb`, or `civil.DateOf(t.UTC())` and `civil.TimeOf(t.UTC())`, from `github.com/golang-sql/civil`, which keep the date or time of day `t` shows in its own zone. `DateTime1` moves a time outside those years to the nearest one, and `VarChar` is for ASCII text.

A MySQL table created with `DATETIME` (whole seconds, rounded) or `BLOB` (64 KiB) columns for these fields keeps them: `AutoMigrate` never changes a column's type, and `Diff` reports each such column in `Changed`, from `datetime` to `DATETIME(6)` or from `blob` to `LONGBLOB`, so `GenerateMigration` writes the commented `MODIFY COLUMN` to review. The length of a binary column is ignored like that of a text one: a `LONGBLOB` column for a field with a `size:`, or a `VARBINARY` column of any length for a `[]byte` field, is no change.

### SQL Server ids

A `UNIQUEIDENTIFIER` column is read as its text, `b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11`, by a string and by every `sql.Scanner`: `uuid.UUID` and `uuid.NullUUID` of `github.com/google/uuid`, and `UniqueIdentifier` and `NullUniqueIdentifier` of `github.com/microsoft/go-mssqldb`. The text is in lower case, as on Postgres; SQL Server itself shows it in upper case, so compare ids as text with `strings.EqualFold`. Declare the type on the field: `orm:"id,pk,type:uniqueidentifier"`.

A `[]byte` and an `any` get the bytes the driver returns. The server keeps the first three groups of an id in reverse, so these aren't the bytes of its text: an id that starts with `b0eebc99` starts with `99 bc ee b0`. They find the row when they are passed back, but don't make a `uuid.UUID` of them. For the same reason a relation whose one key is a `[]byte` and the other a `uuid.UUID` or a string is an error, on Postgres too, when you load it and when `CreateWithRelations` or an association would copy the key: give both fields one type. A `Scan` method of your own gets the text, not the 16 bytes.

With the driver's DSN parameter `guid conversion=true`, use `uuid.UUID` or a string, which read and store the same ids as without it, and not the driver's `UniqueIdentifier` and `NullUniqueIdentifier`: the driver then reverses these twice, so they read back what they stored, but the server and every other type show another id. A `[]byte` and an `any` get the bytes in the order of the text under that parameter, and those no longer find the row.

### SQL Server date and time types

The SQL Server driver takes the types of `github.com/golang-sql/civil` (`civil.Date`, `civil.DateTime`, `civil.Time`) as parameters, but doesn't scan a column into them, and they implement neither `sql.Scanner` nor `driver.Valuer`. A model field of one of them is therefore an error naming the field, and a `query.Raw` into one returns the driver's scan error. Use the driver's own wrappers from `github.com/microsoft/go-mssqldb`, which hold a civil value in both directions and `NULL` with `Valid` false:

| Column | Field type | The civil value |
| --- | --- | --- |
| `DATE` | `mssql.NullDate` | `.Date` |
| `DATETIME`, `DATETIME2`, `SMALLDATETIME` | `mssql.NullDateTime` | `.DateTime` |
| `TIME` | `mssql.NullTime` | `.Time` |

A `time.Time` field reads any of these columns too, as [Times](#times) describes.

## Feature flags

A dialect advertises a bitset of optional capabilities. The query builder consults these to choose a code path — and predicates gated to a feature (JSON key extraction, Postgres JSONB containment, array operators) refuse to build against a dialect that lacks it, so a mistake is a build-time failure rather than opaque SQL (an error matching `liteorm.ErrUnsupported`). Your own code asks the same way, with `sess.Dialect().Features().Has(dialect.FeatReturning)` or a type assertion to a [capability interface](#capability-interfaces). `Dialect.Name()` (`"sqlite"`, `"postgres"`, `"mysql"` for MySQL and MariaDB alike, `"mssql"`) is a label for messages and logs; don't branch on it, since a dialect's support can differ by server version under one name. The flags are below; each is the constant `dialect.Feat` followed by the bold name (`dialect.FeatReturning`):

- **Returning / Output** — return rows from an insert or update. SQLite and Postgres use `RETURNING`; SQL Server uses the T-SQL `OUTPUT` clause.
- **ReturningOld** — an update can also return each row as it was before the statement (Postgres 18+ with `RETURNING WITH (OLD AS …, NEW AS …)`, SQL Server with `OUTPUT DELETED`). [`ReturningChanges`](../guides/query-writing.md#old-and-new-values) needs it. `postgres.Open` asks the server its version; if that fails it logs a warning and leaves the flag off.
- **InsertOnConflict / OnDuplicateKey / Merge** — the three upsert dialects. `ON CONFLICT ... DO UPDATE` (SQLite, Postgres), `ON DUPLICATE KEY UPDATE` (MySQL), `MERGE` (SQL Server).
- **OffsetFetch** — `OFFSET ... FETCH` pagination instead of `LIMIT`/`OFFSET` (SQL Server).
- **OffsetRequiresLimit** — an `OFFSET` must follow a `LIMIT`, so an offset with no limit renders the largest `LIMIT` (SQLite, MySQL).
- **CTE** — `WITH` common table expressions (all four).
- **RecursiveKeyword** — a recursive CTE is spelled `WITH RECURSIVE` (SQLite, Postgres, MySQL). SQL Server's recursive CTEs take no keyword, so the builder emits a plain `WITH` there.
- **JSON** — a native JSON/JSONB column type exists.
- **JSONPath** — `->` / `->>` JSON key extraction with a bound key (SQLite, Postgres). `query.JSON(...).Key(...)` comparisons need it and are rejected at build time on MySQL and SQL Server.
- **JSONKeyIsPath** — the right side of `->>` is read as a JSON path when it starts with `$` (SQLite), so the builder binds a key as a quoted path member and it is always the literal name.
- **NullsOrder** — `ORDER BY` accepts `NULLS FIRST` and `NULLS LAST` (SQLite, Postgres). Elsewhere an explicit placement is a sort key ahead of the column.
- **NullsSortHigh** — a NULL sorts after every other value by default (Postgres); the others sort it first. The builder asks for the NULLs-first form there, so [an order is the same on every backend](../guides/query-reading.md#where-nulls-sort).
- **AggregateInColumnType** — `AVG` and `SUM` compute in the column's own type, so an integer average is truncated and an `INT` sum can overflow (SQL Server). The builder casts the argument there.
- **IntegerAvgIsDecimal** — `AVG` over an integer column is a decimal rounded to a few fraction digits (MySQL). The builder has it computed in double precision there.
- **CountBig** — `COUNT` returns a 32-bit integer and fails past 2,147,483,647 rows, and `COUNT_BIG` returns a 64-bit one (SQL Server). The builder's counts render `COUNT_BIG` there.
- **JSONB** — Postgres binary-JSON containment operators (`@>`, `<@`); narrower than JSON, which only means a native JSON type exists.
- **Array** — native array column type and its operators (Postgres).
- **RowLocking** — a select can lock the rows it reads until the transaction ends: `SELECT … FOR UPDATE` / `FOR SHARE`, with `NOWAIT` (Postgres, MySQL), or table hints (SQL Server). SQLite has no row locks: a lock there is a build error, or is left out with [`liteorm.WithOptionalRowLocks`](configuration.md#withoptionalrowlocks).
- **RowLockHint** — a row lock is a hint on the table, `WITH (UPDLOCK, ROWLOCK)` or `WITH (REPEATABLEREAD, ROWLOCK)`, instead of a clause at the end of the select (SQL Server). A hint covers one table, so a lock on a select with a join, or from a subquery, is a build error there. See [row locks on SQL Server](../guides/concurrency.md#row-locks-on-sql-server).
- **CompoundRowLock** — a row lock on a whole `UNION` compound, which locks the rows of every arm (MySQL, SQL Server). Postgres rejects one, so there it is a build error.
- **LockInShareMode** — a shared row lock is spelled `LOCK IN SHARE MODE` instead of `FOR SHARE` (MariaDB). `ForShare()` renders the server's spelling; `mysql.Open` detects it.
- **NoKeyUpdate** — a row lock for update that lets other transactions insert rows referring to the locked one, `FOR NO KEY UPDATE`, and a shared one that keeps out only a delete or a change of the key, `FOR KEY SHARE` (Postgres). Without it `ForNoKeyUpdate()` takes the lock of `ForUpdate()`, and `ForKeyShare()` that of `ForShare()`.
- **DistinctOn** — `SELECT DISTINCT ON (cols)` (Postgres).
- **IntersectExcept** — the `INTERSECT` and `EXCEPT` set operators (SQLite, Postgres, SQL Server; MySQL has them only from 8.0.31, so the flag is off there).
- **IntersectBindsTighter** — an `INTERSECT` applies before a `UNION` or `EXCEPT` that stands before it (Postgres, SQL Server). The query builder puts what comes before it in parentheses, so that each operator of a chain applies to the result of those before, as on SQLite.
- **Lateral** — a `LATERAL` join, whose subquery may reference columns of earlier `FROM` items (Postgres).
- **FullJoin** — `FULL [OUTER] JOIN`, which keeps the unmatched rows of both sides (SQLite, Postgres, SQL Server; not MySQL).
- **UpdateFrom** — a correlated `UPDATE … FROM <source> WHERE …` (SQLite, Postgres, SQL Server). MySQL spells it `UPDATE … JOIN`, so the flag is off there.
- **Match** — the `MATCH` operator for SQLite virtual-table predicates (FTS5, spellfix1, sqlite-vec).
- **Regexp** — the `GLOB` operator and a `REGEXP` operator evaluated by a function registered on the connection (SQLite, with gosqlite's RE2 `REGEXP`). `sqlite.Regexp` needs it.
- **InsertDefaultValues** — `INSERT INTO t DEFAULT VALUES` writes a row that leaves every column to its default (SQLite, Postgres, SQL Server); MySQL renders such an insert as `INSERT INTO t () VALUES ()`.
- **Identity** — `IDENTITY` / `SERIAL` / `AUTO_INCREMENT` autoincrement.
- **LastInsertID** — the driver returns a usable last-insert id (SQLite, MySQL). A result on another backend may still have a `LastInsertId` method (SQL Server's returns an error), so check the flag, not the method.
- **TransactionalDDL** — schema changes (`CREATE`, `ALTER`, `DROP`) take part in the surrounding transaction and roll back with it (SQLite, Postgres, SQL Server). MySQL commits implicitly on DDL, so the flag is off there. The migration runner wraps each step in a transaction only where it is set, and `AutoMigrate` adopts a previous table name under a lock only where it is set.
- **PartialIndex** — `CREATE INDEX … WHERE <predicate>` (SQLite, Postgres, SQL Server; not MySQL or MariaDB). AutoMigrate builds a soft-delete model's unique index, and any index with a `where:` predicate, as a partial index only where this flag is set.
- **FunctionalIndex** — an index key part may be an expression (SQLite, Postgres, MySQL 8.0.13+; not MariaDB). On a dialect without PartialIndex, AutoMigrate builds a soft-delete model's unique index as a functional index where this flag is set, and as a plain unique index over all rows where neither is ([soft delete](../guides/soft-delete.md#mariadb-and-mysql-before-8013-a-soft-deleted-value-cant-be-reused)). `mysql.Open` detects it.
- **UniqueNullsNotDistinct** — a unique index counts two NULLs as equal (SQL Server). `AutoMigrate` adds `WHERE column IS NOT NULL` to a unique index over a nullable column where this flag is set ([NULLs in a unique index](../guides/indexes-constraints.md#nulls-in-a-unique-index)).
- **BackslashEscapes** — a backslash escapes the character after it in every string literal, `'…'` or `"…"` (MySQL and MariaDB). `mysql.Open` reads the session's `sql_mode` and leaves the flag off when it has `NO_BACKSLASH_ESCAPES`; the mode is read once, so set it in the server's configuration or with the DSN parameter `sql_mode`. The [`?` markers](../guides/query-raw.md#question-marks-in-a-fragment) of a fragment or a `RawWithMarkers` statement, and the [statements of a migration](../guides/migrations.md#how-a-step-is-split-into-statements), are found with that reading, so `'it\'s ?'` is one literal holding a `?`. An index predicate is compared with that reading too, by each string's value, so `'it\'s'` equals `'it''s'`. The catalog lookups `AutoMigrate` and introspection send, and string column defaults, are written so that both modes read them alike (a string holding a backslash as a hexadecimal literal), and a functional index's expression is read back with the escapes MySQL's catalog adds to it undone, so a column whose name holds a quote or a backslash still matches its model. Under `ANSI_QUOTES`, where `"…"` is an identifier, a backslash is still read as an escape there, so an identifier whose name ends in a backslash is misread.
- **SelectItemShadowsColumn** — beside a subquery or view that reads the same table, an `ORDER BY`, `GROUP BY` or `OVER` goes by a selected column of the same name instead of the table's own (a bug of MySQL; not MariaDB). The query builder gives the selected column an alias; see [a table joined with a subquery of itself](../guides/query-joins.md#a-table-joined-with-a-subquery-of-itself).
- **IdentityInsert** — an insert that sets an auto-increment column, such as [the key](../guides/conventions.md#setting-the-key-of-a-new-row), runs between `SET IDENTITY_INSERT ... ON` and `OFF` (SQL Server).
- **SequentialSet** — the assignments of a statement run one after another, so an expression reads the new value of a column assigned before it (MySQL). The builder writes an assignment that is given a column to read before the assignment of that column.
- **SnapshotIsolation** — a `SNAPSHOT` isolation level apart from the standard four (SQL Server). `BeginTx` with `liteorm.IsoSnapshot` is an error on a dialect without it.
- **HashComment / ExecutableComment / MariaDBExecutableComment / NestedComment / BracketQuote / BatchSeparator** — how the migration runner reads a script in the dialect's syntax: `#` starts a line comment (MySQL); `/*! … */` is SQL the server runs (MySQL); so is `/*M! … */` (MariaDB, detected by `mysql.Open`); block comments nest (Postgres, SQL Server); `[name]` quotes an identifier (SQLite, SQL Server); a line holding only `GO` ends a batch that runs whole (SQL Server). See [how a step is split](../guides/migrations.md#how-a-step-is-split-into-statements).

See the [backends reference](backends.md#capability-matrix) for the per-dialect matrix of which flags each backend sets.

## Schema rules

How a dialect writes schema statements isn't a flag but a field of `dialect.SchemaRules`, which it returns from the method of the optional interface `dialect.SchemaRuler`. A dialect without the method has every rule off. As with every optional interface, a type that embeds a `dialect.Dialect` to change one of its methods doesn't have the others by itself, so it has to pass `SchemaRules` on.

- **CreateTableIfNotExists** — `CREATE TABLE IF NOT EXISTS` (SQLite, Postgres, MySQL). SQL Server has no such form, so the migration runner creates its ledger table with a plain `CREATE TABLE` there.
- **DropIndexOnTable** — `DROP INDEX ix ON t` names the table (MySQL, SQL Server); elsewhere an index name is unique within the schema and `DROP INDEX ix` is enough.
- **AlterUniqueConstraint** — a UNIQUE table constraint is dropped and restored with `ALTER TABLE … DROP CONSTRAINT` / `ADD CONSTRAINT … UNIQUE` (Postgres, SQL Server). SQLite cannot change a table's constraints in place, so a generated migration carries a rebuild note instead; MySQL reports a UNIQUE constraint as an ordinary unique index.
- **AlterTableIndexes** — `ALTER TABLE t DROP INDEX a, ADD INDEX b (…)` changes a table's indexes in one statement that applies in full or not at all (MySQL). `AutoMigrate` replaces a changed index with it where DDL is not transactional.
- **FoldsUnquotedIdentifiers** — an unquoted identifier is folded to one case and a quoted one keeps its own, so `"Name"` and `name` are two columns (Postgres). Index predicates are compared accordingly.
- **EscapeString** — `E'…'` is a string literal with backslash escapes (Postgres). An index predicate written with one is compared by the string's value.
- **IndexPrefixLength** — an index can hold only the first N characters of a text column, `KEY (col(N))`, and must do so for a column whose type has no length limit (MySQL and MariaDB). The [`length:`](../guides/indexes-constraints.md#prefix-lengths) option of a model's index takes effect only where this rule is set.
- **ForeignKeyRestrict** / **ForeignKeySetDefault** — a foreign key has the action `RESTRICT` (all but SQL Server) or `SET DEFAULT` (SQLite, Postgres, SQL Server). Creating the table of a model that declares an action the dialect lacks is an error.
- **AddColumnKeyword** — `ALTER TABLE … ADD COLUMN` spells the `COLUMN` keyword (SQLite, Postgres, MySQL); T-SQL's `ALTER TABLE … ADD` takes none.
- **AutoIncrementAfterPrimaryKey** — the autoincrement keyword follows `PRIMARY KEY` in a column definition (SQLite's `INTEGER PRIMARY KEY AUTOINCREMENT`); elsewhere it precedes it (`BIGINT IDENTITY(1,1) PRIMARY KEY`).
- **NullablePrimaryKey** — the column of a primary key can hold NULL, in any number of rows, unless it is declared `NOT NULL` or is an `INTEGER PRIMARY KEY` (SQLite). `AutoMigrate` declares such a key `NOT NULL` in the tables it creates; a table that is there already keeps its definition.
- **CaseInsensitiveTableNames** — a table name matches an existing table whatever its letter case (SQLite; SQL Server under its default collation). Table adoption compares previous table names case-insensitively where this rule is set.

## Capability interfaces

A difference that produces SQL text or a value, rather than a yes/no choice of shape, is an optional interface a dialect implements; LiteORM type-asserts it and falls back to the standard form when a dialect lacks it. Beyond introspection, table renaming and locking (see the [`dialect` package](https://pkg.go.dev/liteorm.org/dialect)):

- **`Savepointer`** — the dialect's own savepoint statements for nested transactions. SQL Server implements it (`SAVE TRANSACTION` / `ROLLBACK TRANSACTION`, no release); the others use `SAVEPOINT` / `ROLLBACK TO SAVEPOINT` / `RELEASE SAVEPOINT`.
- **`InsertLimiter`** — the most bind arguments and rows a multi-row `INSERT` carries, which sets how a bulk insert is split: 10,000 arguments on Postgres and MySQL, 2,000 arguments and 1,000 rows on SQL Server. A dialect without it (SQLite) gets 900 arguments.
- **`ColumnTypeAlterer`** — the statement that changes a column's type in place (Postgres `ALTER COLUMN … TYPE`, MySQL `MODIFY COLUMN`, SQL Server `ALTER COLUMN`). SQLite cannot, so a generated migration notes that the table must be rebuilt. The statement gives the type alone; a generated migration adds what the server would reset with it ([what that is](../guides/migrations.md#generating-a-reviewable-migration)).
- **`ColumnTypeCanonicalizer`** — maps every spelling of a column type (as LiteORM's DDL writes it and as the catalog reports it) to one token, so schema diffing reports a type change only when the types really differ. All four dialects implement it; on a dialect without it, diffing reports no type changes.
- **`NativeTypeMapper`** — the column type of a standard-library struct the driver binds and scans by itself: `netip.Addr`, `netip.Prefix` and `net.IPNet` on Postgres. On a dialect without it a field of one of these types needs a codec, such as `codec:text`.
- **`ReferencedIndexIntrospector`** — the foreign keys that need an index of a table (those that reference it and, on MySQL, its own), with the indexes that serve each. All four dialects implement it; `AutoMigrate` uses it to refuse, before any change, to replace an index a foreign key needs, and to change a table MySQL [won't alter because of one](../guides/indexes-constraints.md#a-foreign-key-that-references-a-non-unique-key-on-mysql). On a dialect without it the server's own error is returned.
- **`IdentifierLimiter`** — the longest identifier, in bytes, that the database keeps whole, for one that keeps fewer than 64 characters (Postgres, 63). `AutoMigrate` shortens a generated [index](../guides/indexes-constraints.md#long-index-names) or [constraint](../guides/indexes-constraints.md#the-constraints-name) name that is longer.
- **`MigrationLocker`** — the lock under which one runner of [Go migrations](../guides/migrations.md#several-instances-of-the-app) works while the others wait, for a transaction or a connection (Postgres advisory locks, MySQL `GET_LOCK`, SQL Server `sp_getapplock`).
- **`SchemaChangeLocker`** — the lock under which `AutoMigrate` makes its changes, so that instances starting together make each one once (Postgres `pg_advisory_xact_lock`, MySQL `GET_LOCK`, SQL Server `sp_getapplock`). SQLite's own write lock covers the whole database, so it needs none.
- **`StringLiteralQuoter`** — a string literal for column defaults where the standard `'…'` doesn't hold every string: Postgres and MySQL (a backslash, which `standard_conforming_strings` or the SQL mode may make an escape character; a string holding one is written as `E'…'` on Postgres and as a hexadecimal literal on MySQL, which read the same under every mode) and SQL Server (characters outside the database's code page).

## Notable quirks

Some dialect differences leak into behavior you should be aware of:

- **SQL Server `OFFSET`/`FETCH` needs `ORDER BY`.** T-SQL's `OFFSET ... FETCH` pagination is only valid with an `ORDER BY`, so a limited or offset query with no `OrderBy` gets `ORDER BY (SELECT NULL)` added automatically, or `ORDER BY 1` (its first select column) for a `DISTINCT` or compound query, which may order only by its select list. That order is arbitrary: order the query yourself when the pages must be stable. `FETCH NEXT 0` is rejected, so `Limit(0)` skips past every row instead and returns none, as on the other backends.
- **MySQL has no partial index.** A soft-delete model's unique index is a functional index on MySQL 8.0.13+ and a plain unique index over all rows on MariaDB and older MySQL, where a soft-deleted row's value can't be reused. One declared with `includedeleted` is a plain unique index everywhere; see [soft delete](../guides/soft-delete.md#unique-columns-are-freed-on-soft-delete).
- **MySQL 9 and later can return an argument in place of a NULL.** This is a bug of the server, seen in 9.7.4 and 26.10.0 and not in 8.4. It takes a query that finds its row by a primary or unique key, left-joins a table, selects an integer column of that table and compares the same column with an argument in an `OR`: `score.Eq(7)` or `score.IsNull()` in `query.Or` returns 7 where the score is NULL. The columns of the model's own table are read right. Write the comparison as `query.RawPredicate("orgs.score <=> ?", 7)`, which is right there, or select the column in a query of its own.
- **SQLite `time.Time` wants a `TIMESTAMP`-affinity column.** A `time.Time` (or `sql.NullTime`) field maps to a column declared `TIMESTAMP` so the driver round-trips a real time value instead of returning a bare string. When you hand-write SQLite DDL for a time column, declare it with `TIMESTAMP` affinity.

## See also

- [Backends reference](backends.md) — opening each backend and the capability matrix.
- [Errors](../guides/errors.md) — how each dialect's native errors map to portable sentinels.
- Full API: [`liteorm.org/dialect`](https://pkg.go.dev/liteorm.org/dialect).
