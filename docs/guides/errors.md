# Errors

Every backend reports constraint violations and transaction failures in its own dialect — a SQLite extended result code, a Postgres SQLSTATE, a MySQL error number. LiteORM normalizes these into a small set of typed sentinel errors you can test with `errors.Is`, so the same code recognizes a unique-constraint violation whether it ran against SQLite or Postgres.

The normalization is non-destructive: each backend dual-wraps the sentinel *and* the original driver error, so `errors.Is(err, liteorm.ErrUnique)` and `errors.As(err, &driverErr)` both keep working. You lose nothing by getting the portable sentinel.

## The sentinels

All of them live in the core package, `liteorm.org` (imported as `liteorm`):

| Sentinel | Meaning |
|---|---|
| `liteorm.ErrNoRows` | a single-row read, or an update or delete by primary key, found no row |
| `liteorm.ErrUnique` | a unique or primary-key constraint |
| `liteorm.ErrForeignKey` | a foreign-key constraint |
| `liteorm.ErrNotNull` | a not-null constraint |
| `liteorm.ErrCheck` | a check constraint |
| `liteorm.ErrExclusion` | an exclusion constraint, which only Postgres has |
| `liteorm.ErrDeadlock` | a deadlock was detected (retryable) |
| `liteorm.ErrSerialization` | a serialization failure (retryable) |
| `liteorm.ErrLockTimeout` | gave up waiting for a lock (retryable) |
| `liteorm.ErrReadOnly` | a write in a read-only transaction or database (not retryable) |
| `liteorm.ErrPermission` | the connected user is not allowed to do what the statement asks (not retryable) |
| `liteorm.ErrAuthentication` | the server refused the login (not retryable) |
| `liteorm.ErrUnknownResult` | the connection broke before the database answered a `COMMIT`, so [nobody knows whether the transaction is stored](transactions.md#when-a-commit-gets-no-answer) (not retryable) |
| `liteorm.ErrInvalidArgument` | a bind argument the databases disagree on: an unsigned integer above `math.MaxInt64` (but for a `BIGINT UNSIGNED` field), a floating-point NaN or infinity, or a time in a year the database doesn't store; on a remote SQLite session also a string that isn't valid UTF-8 |
| `liteorm.ErrManagedTransaction` | `Commit` or `Rollback` on the transaction that `Transaction` or `TransactionRetry` (or its `Value` form) passed to your function, which the helper ends itself |
| `liteorm.ErrUnsupported` | the backend or the dialect cannot perform the operation (matched by the three below and by LiteORM's errors for a feature the backend or dialect lacks) |
| `liteorm.ErrNoTransactions` | `Begin`, `BeginTx`, `Transaction` or `TransactionRetry` on a backend that does not support transactions |
| `liteorm.ErrNoConnPinning` | `DB.RunPinned` on a backend that cannot pin a connection |
| `liteorm.ErrNoPing` | `DB.Ping` on a backend that cannot ping its database |

`liteorm.ErrNoRows` *is* `database/sql.ErrNoRows`, so `errors.Is` against either works uniformly across backends.

The last six come from LiteORM, not from a database error. `ErrManagedTransaction` reports a mistake in the function (see [transactions](transactions.md#the-closure-helper)). `ErrNoTransactions`, `ErrNoConnPinning` and `ErrNoPing` report a capability the backend doesn't implement; the four bundled backends implement all three, so you meet them only with a [backend of your own](../reference/backends.md#writing-a-backend).

`ErrUnsupported` is the one to test in portable code: a request the backend or dialect can't carry out fails with an error that names the dialect and the missing feature and matches `liteorm.ErrUnsupported` under `errors.Is`. That covers `ErrNoTransactions`, `ErrNoConnPinning` and `ErrNoPing`, a builder clause or predicate the dialect lacks (`RETURNING` on MySQL, `DISTINCT ON` outside Postgres, a JSONB or array operator), an upsert on a dialect with no upsert syntax, an isolation level, `ReadOnly` or `Deferrable` the backend can't begin (`ReadOnly` on SQL Server or on a remote SQLite session), schema introspection or table adoption on a dialect without it, `liteorm.ExplainPlan` on a dialect with no plan form, an index predicate on a server with neither partial nor functional indexes, a migration step that needs one connection on a backend that can't pin one, and a SQLite-only operation on a session that can't carry it (`sqlite.ErrUnsupportedSession`). It also matches the standard library's `errors.ErrUnsupported`. These errors are refusals, raised before any SQL runs, so retrying doesn't help; take another path on that backend:

```go
rows, err := query.Update[User](db).Set(query.Col[string]("status").To("archived")).Filter(query.Col[int64]("id").Eq(id)).Returning(ctx)
if errors.Is(err, liteorm.ErrUnsupported) {
	// this dialect has no RETURNING: update, then read the rows back
}
```

`ErrInvalidArgument` is refused before any SQL runs too, on every backend. A `uint64` (or `uint`) above `math.MaxInt64` doesn't fit the `BIGINT` its field maps to, and a NaN or an infinity is stored by one database, turned into NULL by another and refused by a third, so LiteORM refuses them everywhere, in writes and filters alike; inside a Postgres transaction the refusal doesn't abort the transaction. The check sees through pointers, named types and `driver.Valuer`s such as `sql.NullFloat64`; it doesn't look inside a slice bound as one argument, such as a Postgres array. The message names the argument's position (or the column, in a bulk insert), never its value. Use a nullable field for a missing measurement, and a string field on a `NUMERIC` column for a larger integer. On MySQL and MariaDB a field that declares `type:bigint unsigned` takes every `uint64`: see [column types](../reference/dialects.md#column-types).

Two databases have a rule for times as well. SQL Server stores the years 1 to 9999, and its driver would move any other time into them, so writing one is refused. A time of day read with `time.Parse` is in the year 0: a field tagged `type:time` stores it. SQLite keeps times as text, which neither reads back nor sorts with a year before 0 or after 9999, so such a time is refused in writes and in filters.

Not every backend can produce every sentinel. Test for the ones relevant to your code; an unrecognized error passes through unchanged so you can still inspect it. This is what each backend's native error maps to:

| Sentinel | SQLite | Postgres | MySQL | SQL Server |
|---|---|---|---|---|
| `ErrUnique` | `SQLITE_CONSTRAINT_UNIQUE`, `_PRIMARYKEY`, `_ROWID` | `23505` | `1062` | `2627`, `2601`, `1505`, also before a `1750` |
| `ErrForeignKey` | `SQLITE_CONSTRAINT_FOREIGNKEY`, and `_TRIGGER` for a key with `RESTRICT` | `23503`, `23001` | `1452`, `1451` | `547` (a FOREIGN KEY or REFERENCE conflict) |
| `ErrNotNull` | `SQLITE_CONSTRAINT_NOTNULL` | `23502` | `1048`, `1364` | `515` |
| `ErrCheck` | `SQLITE_CONSTRAINT_CHECK` | `23514` | `3819`, MariaDB `4025` | `547` (a CHECK conflict) |
| `ErrExclusion` | — | `23P01` | — | — |
| `ErrDeadlock` | — | `40P01` | `1213` | `1205` |
| `ErrSerialization` | `SQLITE_BUSY_SNAPSHOT` | `40001` | —, MariaDB `1020` | `3960`, `3961` |
| `ErrLockTimeout` | `SQLITE_BUSY`, `SQLITE_LOCKED` | `55P03` | `1205`, `3572` | `1222` |
| `ErrReadOnly` | `SQLITE_READONLY` and its extended codes | `25006` | `1792`, `1836`, `1874`, `1290` (`--read-only`, `--super-read-only`) | `3906` |
| `ErrPermission` | `SQLITE_AUTH` | `42501` | `1044`, `1142`, `1143`, `1227`, `1370` | `229`, `230`, `262`, `297`, `300`, `916`, `15247` |
| `ErrAuthentication` | — | `28P01`, `28000`, a login PgBouncer refuses (`08P01`) | `1045`, `1698` | `18456` |

SQLite reports a busy database in two ways. `SQLITE_BUSY_SNAPSHOT` means a transaction that started by reading in WAL mode tried to write after another connection committed; only re-running the whole transaction resolves it, so it is `ErrSerialization`. It arises only with the deferred transaction lock: `sqlite.Open` begins read-write transactions with `BEGIN IMMEDIATE`, which takes the write lock up front. Any other `SQLITE_BUSY` or `SQLITE_LOCKED` means a lock was still held when the busy timeout ran out, so it is `ErrLockTimeout`.

MySQL reports a NOT NULL column left out of an INSERT, when it has no default, as `1364` in strict mode (the default) and a NULL written to one as `1048`; both are `ErrNotNull`. SQL Server reports a foreign-key and a check conflict with the same number, `547`, and tells them apart only in the message: LiteORM reads the constraint kind from the T-SQL keyword the message names it by (`FOREIGN KEY` or `REFERENCE`, `CHECK`), which stays untranslated in every server language, ignoring the quoted constraint, table and column names.

On SQL Server, `ErrSerialization` comes from a transaction under `SNAPSHOT` isolation: `3960` means it tried to update a row that another transaction changed and committed after the snapshot began, and `3961` means another transaction changed the definition of a table it reads. SQL Server rolls the transaction back in both cases; run the whole transaction again.

On MariaDB, `ErrSerialization` means a transaction tried to change or lock a row that another transaction changed and committed after the first one's snapshot was taken (`1020`, "Record has changed since last read"). MariaDB checks for this at its default isolation level while `innodb_snapshot_isolation` is on, which is the default in its current releases; MySQL applies the change to the row's latest version instead. Only the statement fails and the transaction stays open; roll it back before you retry.

`ErrLockTimeout` covers both a lock wait that outlasted the connection's timeout (Postgres `lock_timeout`, MySQL `innodb_lock_wait_timeout`, SQL Server `LOCK_TIMEOUT`, SQLite `busy_timeout`) and a `NOWAIT` locking read that found the row taken. On MySQL and SQL Server only the statement fails and the transaction stays open; roll it back before you retry.

`ErrReadOnly` means the database refused a write because it can't accept one: the transaction began with `TxOptions.ReadOnly` (see [transaction options](transactions.md#transaction-options)), the server or database is read-only (a Postgres hot standby, a MySQL server running with `--read-only` or `--super-read-only`, a SQL Server database set `READ_ONLY`), or a SQLite file or connection is read-only. Running the same write again fails the same way, so `IsRetryable` is false for it. MySQL `1290` also reports other server options, such as `--secure-file-priv`; only the read-only options map to `ErrReadOnly`.

`ErrPermission` and `ErrAuthentication` tell the two ways apart in which a server turns a user down: `ErrAuthentication` is a login it refuses, and `ErrPermission` a statement the logged-in user has no privilege for. `ErrAuthentication` normally comes from a backend's `Open`, and from a later statement when the pool opens another connection after the credentials changed. A database the user may not enter is `ErrPermission` on MySQL (`1044`) and Postgres (`42501`). SQLite has no users: there `ErrPermission` means that an authorizer set on the connection refused the statement, and `ErrAuthentication` never occurs.

SQL Server doesn't always say that a permission is missing. A `DROP` or `ALTER` of a table the user may not change fails with "it does not exist or you do not have permission", and opening a database the login can't enter fails with "Cannot open database". Both could mean something else, so LiteORM leaves them unclassified.

## Finished handles

Using a handle after its end is an error on every backend, testable with the standard library's sentinels:

| Handle | Error |
|---|---|
| a transaction or savepoint after `Commit` or `Rollback`, or a savepoint that ended with an older one (see [savepoints](transactions.md#nested-transactions-are-savepoints)) | matches `sql.ErrTxDone` |
| a transaction the database has [ended itself](transactions.md#when-the-database-ends-the-transaction), or whose connection is closed, once a nested one found out; on a remote quicSQL session also without a nested one | matches `liteorm.ErrTransactionLost` and `sql.ErrTxDone`, and wraps the error that led to it |
| the pinned `*liteorm.DB` of `DB.RunPinned` after the callback returned | matches `sql.ErrConnDone` |
| the handle of `sqlite.PinNative` or `sqlite.PinConn` after its `release` | matches `sql.ErrConnDone` |
| a Postgres `Listener` after `Close` | `postgres.ErrListenerClosed` |

`RunPinned` ends what its callback leaves open before it gives the connection back: unclosed rows are closed, and an unfinished transaction is rolled back. Since that loses the transaction's writes, `RunPinned` returns an error for it when the callback returned none. The `release` of `sqlite.PinNative` and `sqlite.PinConn` does the same and returns the error itself.

## Classifier helpers

For the common checks there are one-line predicates over the sentinels, so you can skip spelling out `errors.Is`: `liteorm.IsUniqueViolation(err)`, `IsForeignKeyViolation`, `IsNotNullViolation`, `IsCheckViolation`, `IsExclusionViolation`, `IsNoRows`, and `IsRetryable` (true for a deadlock, a serialization failure or a lock timeout). Each matches anywhere in the wrapped error chain and is exactly equivalent to the corresponding `errors.Is`.

## Detecting a unique-violation

```go
err := repo.Create(ctx, &User{Email: "ada@example.com"})
if liteorm.IsUniqueViolation(err) {
	// e.g. surface a 409 Conflict: the email is already taken
	return errEmailTaken
}
if err != nil {
	return err
}
```

This branch fires identically on a SQLite `SQLITE_CONSTRAINT_UNIQUE`, a Postgres `23505`, and a MySQL duplicate-key error.

## Exclusion constraints

An [exclusion constraint](https://www.postgresql.org/docs/current/ddl-constraints.html#DDL-CONSTRAINTS-EXCLUSION) keeps rows apart that overlap rather than ones that are equal, such as two bookings of a room. Only Postgres has them, so declare one in a [migration](migrations.md). A write that breaks it is `ErrExclusion`, not `ErrUnique`, and so is one that breaks a primary key or a unique constraint `WITHOUT OVERLAPS`:

```go
err := repo.Create(ctx, &Booking{Room: 7, During: during})
if liteorm.IsExclusionViolation(err) {
	return errRoomTaken
}
```

## Finding out which constraint

A table often has several constraints of one kind: is it the email address that is taken, or the user name? `liteorm.ViolationOf(err)` returns a `liteorm.Violation` with the names the database reports, and `false` for an error that is no violation. It finds them however the error is wrapped, also in what `Transaction` returns:

```go
v, _ := liteorm.ViolationOf(err)
switch {
case !liteorm.IsUniqueViolation(err):
	return err
case v.Constraint == "ux_users_email" || slices.Contains(v.Columns, "email"): // the second for SQLite
	return errEmailTaken
default:
	return errNameTaken
}
```

A field the database doesn't report is empty, and each reports something else:

| Broken | SQLite | Postgres | MySQL | MariaDB | SQL Server |
|---|---|---|---|---|---|
| unique constraint or primary key | table, columns | table, constraint | table, constraint | constraint | table, constraint |
| unique index on an expression | constraint | table, constraint | table, constraint | — | — |
| foreign key, a row without a parent | nothing | table, constraint | table, constraint, columns | table, constraint, columns | constraint |
| foreign key, a parent with other rows | nothing | table, constraint | table, constraint, columns | table, constraint, columns | table, constraint, the column if it is one |
| `NOT NULL` | table, column | table, column | column | column | table, column |
| `CHECK` | constraint | table, constraint | constraint | table, constraint | table, constraint, the column if it is one |
| exclusion constraint | — | table, constraint | — | — | — |

- `Constraint` is the name of the constraint or of the unique index. A constraint you don't name gets one from the database, so name those you ask for: `uniqueindex:name`, or the [names LiteORM gives](indexes-constraints.md#unique-columns). The primary key is `PRIMARY` on MySQL and MariaDB.
- `Table` is the table that has the constraint, without its schema. For a parent that can't be deleted it is the table of the rows that refer to it, and in a partitioned table on Postgres it is the partition.
- A `CHECK` without a name, which is what the [`check` option](indexes-constraints.md) of a field makes, has a name of the server's own on Postgres, MySQL and SQL Server. MariaDB reports the column of such a check, in `Columns`. SQLite writes its expression in the message, which isn't reported, unless it is a single word: then nothing tells it from a name.

Only Postgres sends the names on their own. For the other databases LiteORM reads them from the message of the driver's error, and leaves out what isn't certain: a name with a dot in it where the message writes `table.column` without quotes, everything when the server's messages are in another language than English, and a foreign key on MySQL when the user has no rights on the other table, since the message then says nothing. The sentinel is the same there, so treat an empty `Violation` as a violation you know no more about.

## Detecting not-found

Single-row reads return `liteorm.ErrNoRows` when nothing matches, and so do the repositories' updates and deletes by primary key when no row has the key:

```go
user, err := repo.Get(ctx, id)
if errors.Is(err, liteorm.ErrNoRows) {
	return errUserNotFound
}
if err != nil {
	return err
}
// use user
```

## Recovering the driver error

Because the original error is wrapped alongside the sentinel, you can still reach the driver-specific type when you need the raw code or message:

```go
import "github.com/jackc/pgx/v5/pgconn"

var pgErr *pgconn.PgError
if errors.As(err, &pgErr) {
	log.Printf("postgres %s: %s", pgErr.Code, pgErr.ConstraintName)
}
```

## Retrying transient failures

`ErrDeadlock`, `ErrSerialization` and `ErrLockTimeout` indicate the transaction can be retried. Test them together with `liteorm.IsRetryable` rather than one sentinel at a time, since the same contention surfaces as a different one on each backend, and let `liteorm.TransactionRetry` run the retry loop with a fresh transaction per attempt:

```go
err := liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 5}, func(tx *liteorm.Tx) error {
	return doWork(ctx, tx)
})
```

See [Transactions](transactions.md#retrying-on-contention) for the policy and the per-backend details.

## See also

- [Migrations](migrations.md) — `ErrUnique` and friends show up while syncing schema.
- [Backends reference](../reference/backends.md) — which sentinels each backend can produce.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org).
