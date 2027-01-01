---
name: using-liteorm
description: Use when starting with liteorm — picking the query (explicit) vs orm (declarative) front-end, opening a backend, creating the schema, doing first CRUD, wiring transactions, testing against `:memory:`, or checking pool stats and query plans.
---

# Using liteorm

liteorm is a CGo-free Go data library: two front-ends over one shared core. You open a backend once, get a `*liteorm.DB`, and pass it (or a transaction) as a `liteorm.Session` to whichever front-end you use. Backends import the driver; the core and front-ends do not.

## Choose a front-end

| Front-end | Import | Choose it when |
| --- | --- | --- |
| `query` | `liteorm.org/query` | You want explicit, typed SQL building: column predicates, joins, subqueries, unions, a CRUD `Repo`. Closest to SQL. |
| `orm` | `liteorm.org/orm` | You want declarative models: struct tags, AutoMigrate, associations, hooks, soft delete. Higher level. |

They share one core and one `Session`, so you can mix them on the same connection or transaction. Pick per task, not per project.

## Open a backend

```go
import (
    "liteorm.org/dialect/sqlite"
    "liteorm.org/dialect/postgres"
)

db, err := sqlite.Open(ctx, "app.db")            // *liteorm.DB
// or: db, err := postgres.Open(ctx, dsn)   // ctx-first; also mysql.Open, mssql.Open
if err != nil {
    return err
}
defer db.Close()
```

| Backend | Open |
| --- | --- |
| SQLite | `sqlite.Open(ctx, path, ...opts)` (a path, `":memory:"` or a `file:` URI whose parameters configure the driver; an unknown parameter is an error, and so are parameters behind a plain path) — also `sqlite.OpenEncrypted(ctx, path, key)`, `sqlite.OpenConfig(ctx, cfg)`; binds every `time.Time` argument in UTC |
| Postgres | `postgres.Open(ctx, dsn, ...opts)`, or `postgres.OpenConfig(ctx, cfg)` with a `*pgxpool.Config` from `pgxpool.ParseConfig`; `postgres.WithTimestampLocation(loc)` for a database whose `TIMESTAMP` columns hold local time (without it they hold UTC, whatever zone a `time.Time` has; `TIMESTAMPTZ`, the default, needs nothing) |
| MySQL, MariaDB | `mysql.Open(ctx, dsn, ...opts)` — MySQL 8.0 / MariaDB 10.11 or later; forces `clientFoundRows` and `parseTime`; keep the driver's `loc` at its UTC default; `mysql.OpenConfig(ctx, cfg)` takes the driver's `*mysql.Config` |
| SQL Server | `mssql.Open(ctx, dsn, ...opts)` — binds every `time.Time` argument in UTC; `mssql.WithLocation(loc)` for a database whose `DATETIME2`/`DATETIME` columns hold local time; `mssql.OpenConfig(ctx, mssql.Config{Host, Port, Database, User, Password, AppName, DialTimeout, RootCAs})` needs no DSN and no driver import (embedded CA, unescaped password), always encrypted and verified; `mssql.OpenConnector(ctx, connector)` takes a driver connector (access token, session settings) |

`opts` are portable `liteorm.Option`s: `WithLogger(*slog.Logger)`, `WithLogArgs(bool)`, `WithObserver(...liteorm.Observer)`, `WithStrictScan(bool)` (reads into a struct fail on an unmatched result column or field; see the query-builder skill), `WithNullAsZero(bool)` (a NULL sets a struct field that can't hold one to its zero value instead of failing; single-column reads still fail), `WithOptionalRowLocks(bool)` (SQLite runs a query with `ForUpdate`/`ForShare`/`SkipLocked`/`NoWait` without the lock instead of failing; no effect elsewhere), `WithClock(func() time.Time)` (the clock of automatic timestamps and soft deletes, read back with `db.Now()`/`tx.Now()`; default UTC now), and `WithPool(liteorm.PoolLimits{MaxOpen, MaxIdle, MaxLifetime, MaxIdleTime})` to size the connection pool on every backend (a zero field keeps the driver's or the DSN's setting; Postgres has no idle cap, so `MaxIdle` has no effect there).

## Create the schema

`orm.AutoMigrate` creates a model's table and indexes, and later adds the columns and indexes the model gains. It needs only the struct, so a program that queries through `query` alone uses it too; hand-written SQL through `db.Exec` or the `migrate` runner works as well.

```go
type User struct {
    ID    int64
    Name  string
    Email string `orm:"email,unique"`
}
func (User) TableName() string { return "users" }

if err := orm.AutoMigrate[User](ctx, db); err != nil { // run it at every start
    return err
}
// several models, referenced tables first:
// orm.AutoMigrateAll(ctx, db, []any{User{}, Order{}})
```

It never drops a column or changes a type. An index in the database that differs from the model's is left as it is, with a logged warning; pass `orm.WithReplaceChangedIndexes()` to replace it. See the migrations skill.

## First CRUD

`query` front-end:

```go
repo := query.NewRepo[User](db)
u := User{Name: "Ada", Email: "ada@x.io"}
_ = repo.Insert(ctx, &u)          // PK read back into u via RETURNING
got, _ := repo.Get(ctx, u.ID)     // ErrNoRows if missing
u.Name = "Ada L."
_ = repo.Update(ctx, &u)          // ErrNoRows if no row has u.ID
_ = repo.Delete(ctx, u.ID)        // ErrNoRows if missing
```

`orm` front-end (declarative — `Create`, soft-delete-aware reads, hooks):

```go
repo := orm.NewRepo[User](db)
u := User{Name: "Ada", Email: "ada@x.io"}
_ = repo.Create(ctx, &u)
got, _ := repo.Get(ctx, u.ID)
```

A model is just a struct with a `TableName() string` method. No method ⇒ the table name is `snake_case(TypeName)`, singular by default (opt into plurals globally with `orm.UseNamingStrategy(orm.NativePluralNaming)`, or gorm's exact table and column names with `orm.UseNamingStrategy(orm.GormNaming)`).

## Session & transactions

`liteorm.Session` is the one interface both front-ends take. Both `*liteorm.DB` and a transaction satisfy it, so the same code runs on a connection or inside a tx.

Prefer the closure helper — it commits when `fn` returns nil and rolls back on an error or panic:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
    if err := orm.NewRepo[User](tx).Create(ctx, &u); err != nil {
        return err // rolls back
    }
    _, err := query.Select[User](tx).Filter(...).All(ctx) // read via query — SAME tx
    return err
})

// Retry the whole transaction on a deadlock, serialization failure or lock timeout
// (liteorm.IsRetryable); fn must be safe to run more than once.
err = liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 3}, func(tx *liteorm.Tx) error {
    return orm.NewRepo[User](tx).Update(ctx, &u)
})
```

`liteorm.TransactionValue(ctx, db, func(tx *liteorm.Tx) (R, error) {…}) (R, error)` and `liteorm.TransactionRetryValue` are the same helpers for a function that returns a value: you get it once the transaction has committed, and the zero `R` with any error.

All four forms take a `liteorm.TxOptions` as a last argument (`liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}`), and a `*Tx` in place of the `*DB` (parameter type `liteorm.Transactor`, a `Session` with `QueryRow` that can also begin a transaction, so a function that takes one runs statements on it as well): the function then runs in a savepoint, options are an error, and a retry form runs it once, since only the outermost transaction can be retried.

Or drive it by hand:

```go
tx, err := db.Begin(ctx)          // *Tx, also a Session; rolled back when ctx ends
defer tx.Rollback(ctx)           // no-op after Commit

_ = orm.NewRepo[User](tx).Create(ctx, &u)             // write via orm
rows, _ := query.Select[User](tx).Filter(...).All(ctx) // read via query — SAME tx

_ = tx.Commit(ctx)
```

Inside `Transaction`/`TransactionRetry` don't call `Commit` or `Rollback` on the `tx` you were given: they return `liteorm.ErrManagedTransaction` and the transaction is rolled back. Return an error to roll back.

Nested `tx.Begin(ctx)` opens a savepoint; `Rollback` undoes just that savepoint. With a context that has ended, both return its error and the savepoint stays open: roll it back with a live one. Ending a savepoint also ends any opened after it; an ended handle returns an error matching `sql.ErrTxDone`. When the database has ended the whole transaction (a canceled write on SQLite, a deadlock on MySQL, a statement canceled while it runs on Postgres and MySQL, whose drivers close the connection), the nested one's error and every later one on the outer `tx` match `liteorm.ErrTransactionLost`: return it. If the connection breaks during `COMMIT`, the result is unknown: the error matches `liteorm.ErrUnknownResult`, `IsRetryable` is false and nothing is retried, and a program that must know looks for a row it stored in the transaction. Any other `Commit` error means nothing is stored. You pick one front-end's `NewRepo`/`Select` per call but pass the same `tx` to both.

Other code in the same transaction (sqlc, a job queue, another ORM): lend LiteORM's with `postgres.Tx(tx)` (a `pgx.Tx`) or `sqlite.SQLTx(tx)` / `mysql.SQLTx(tx)` / `mssql.SQLTx(tx)` (a `*sql.Tx`), or take theirs with `tx, err := postgres.WrapTx(db, pgxTx)` / `mysql.WrapTx(db, sqlTx)`, begun on the pool of `postgres.Pool(db)` / `mysql.SQLDB(db)`. Whoever began the transaction ends it: `Commit`/`Rollback` on a wrapped one return `liteorm.ErrManagedTransaction`, and `liteorm.Transaction` on it is a savepoint.

## Ordering and NULLs

`OrderBy` takes typed terms in both front-ends: `query.Select[User](db).OrderBy(query.Asc(query.Col[string]("name")))` and `orm.NewRepo[User](db).OrderBy(query.Desc(query.Col[int64]("id")))`. NULL sorts as the smallest value on every backend (first under `Asc`, last under `Desc`); chain `.NullsFirst()` / `.NullsLast()` to choose. A `query.RawOrderTerm("...")` keeps the server's own NULL order.

## One row of raw SQL

`QueryRow` on a `*liteorm.DB`, `*liteorm.Tx` or `liteorm.Transactor` works like `database/sql`'s: errors wait for `Scan`, which returns `liteorm.ErrNoRows` when there is no row. The SQL is sent as written, so use the backend's placeholders (`?` on SQLite and MySQL, `$1` on Postgres, `@p1` on SQL Server).

```go
var n int64
err := db.QueryRow(ctx, "SELECT count(*) FROM users WHERE name = ?", name).Scan(&n)
```

Always call `Scan`; until then the row holds a connection. It is a method of the two handles, not of the `Session` interface.

`*liteorm.DB` is safe for concurrent use, and so is a repository made on it; a `*Tx` is one connection, so use it from one goroutine at a time.

## Errors are normalized (errors.Is across backends)

```go
errors.Is(err, liteorm.ErrNoRows)          // also sql.ErrNoRows
errors.Is(err, liteorm.ErrUnique)
errors.Is(err, liteorm.ErrForeignKey)
errors.Is(err, liteorm.ErrNotNull)
errors.Is(err, liteorm.ErrCheck)
liteorm.IsExclusionViolation(err)         // ErrExclusion: overlapping rows; only Postgres has exclusion constraints
errors.Is(err, liteorm.ErrDeadlock)
errors.Is(err, liteorm.ErrSerialization)
errors.Is(err, liteorm.ErrLockTimeout)
liteorm.IsRetryable(err) // any of the three above: roll back and retry
errors.Is(err, liteorm.ErrUnknownResult)  // the connection broke during COMMIT: stored or not, nobody knows; not retryable
errors.Is(err, liteorm.ErrReadOnly)       // write in a read-only tx or database; not retryable
errors.Is(err, liteorm.ErrPermission)     // the user may not do what the statement asks
errors.Is(err, liteorm.ErrAuthentication)           // the server refused the login (from Open)
errors.Is(err, liteorm.ErrInvalidArgument) // a uint64 above math.MaxInt64 (but for a type:bigint unsigned field), NaN or ±Inf as an argument; refused before any SQL runs
errors.Is(err, liteorm.ErrUnsupported)    // the backend/dialect can't do this (RETURNING on MySQL, DISTINCT ON off Postgres, …); refused before any SQL runs
errors.Is(err, liteorm.ErrManagedTransaction) // Commit/Rollback on the tx a Transaction function was given
```

Which constraint: `v, ok := liteorm.ViolationOf(err)` (`ok` for any constraint sentinel) has `v.Table`, `v.Constraint`, `v.Columns`, each empty where the database doesn't report it. SQLite reports the columns of a unique constraint, not its name, and nothing for a foreign key; the others report the name. Portable: `v.Constraint == "ux_users_email" || slices.Contains(v.Columns, "email")`. Don't parse the message yourself.

## SQLite: one writer at a time

`sqlite.Open` turns on WAL, a 5-second busy timeout and foreign keys, and begins read-write transactions with `BEGIN IMMEDIATE`. Readers never wait for the writer; writers queue for the busy timeout, then fail with `liteorm.ErrLockTimeout`. Keep write transactions short, don't call the network inside one, begin long reads with `db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})`, and wrap contended writes in `TransactionRetry`. Inside a transaction, run everything on the `tx`: a write through `db` there waits for the transaction's own lock.

## Test against SQLite

Give each test its own in-memory database. `:memory:` is private to its handle and shared by the handle's connections, so tests can run in parallel:

```go
func newTestDB(t *testing.T) *liteorm.DB {
    t.Helper()
    db, err := sqlite.Open(t.Context(), ":memory:")
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { db.Close() })
    if err := orm.AutoMigrate[User](t.Context(), db); err != nil {
        t.Fatal(err)
    }
    return db
}
```

With a shared, slow-to-migrate schema, begin a transaction per test, pass the `tx` to the code under test, and roll it back. Assert on the sentinels (`errors.Is(err, liteorm.ErrUnique)`), never on message text. Text comparison, decimals and lock behavior differ between backends, so run what depends on them against the production one. To make a chosen statement fail, wrap `db.Querier()` in a `Querier` and `Beginner` of your own and pass it to `liteorm.New`; copy the wrapper from [the testing guide](../../docs/guides/testing.md#make-a-statement-fail) (observers can't return an error).

## Check performance

- `stats, ok := db.Stats()` returns a `liteorm.PoolStats`; a growing `WaitCount` / `WaitDuration` means the pool is too small or connections are held too long.
- `db.Ping(ctx)` is one real round trip, for a health check (not logged, not observed; give it a deadline).
- `plan, err := query.Select[User](db).Filter(...).ExplainPlan(ctx)` returns a `*liteorm.Plan` without running the query (`fmt.Println(plan)`); `liteorm.ExplainPlan(ctx, sess, sql, args...)` does it for your own SQL. `SCAN` on a large table means a missing index. SQLite only; elsewhere the error matches `liteorm.ErrUnsupported`, so run the server's own `EXPLAIN`.
- Stream large results with `.Iter(ctx)`, and insert many rows with `query.NewRepo[T](db).InsertMany` or `orm.NewRepo[T](db).CreateMany`.

## Deeper

- Guides: [query](../../docs/guides/query.md) · [orm](../../docs/guides/orm.md) · [concurrency](../../docs/guides/concurrency.md) · [testing](../../docs/guides/testing.md) · [performance](../../docs/guides/performance.md)
- API: https://pkg.go.dev/liteorm.org
