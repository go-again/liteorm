# Configuration

LiteORM is configured at `Open` time — there is no global default DB and no config file. Every backend's `Open` takes the same variadic `liteorm.Option` values, plus a backend-specific connection argument (a path, a DSN, or the driver's own configuration). This page catalogs the portable options, the per-backend config objects and [where every other option set is described](#options-of-the-other-packages); for how to open each backend see [Backends](backends.md), and for the observability options in depth see [Observability](../guides/observability.md) and [Logging](../guides/logging.md).

## Open-time options

The options are functions of type `liteorm.Option`. They are portable — the same ones work on every backend, because each backend's `Open` forwards them to `liteorm.New`.

| Option | Signature | Effect | Default |
| --- | --- | --- | --- |
| `WithLogger` | `WithLogger(l *slog.Logger) Option` | Sets the `slog.Logger` for statement logging. Every statement logs at debug level, so logging is silent unless `l` is enabled for `slog.LevelDebug`. A `nil` logger is replaced with a discard handler. | `slog.Default()` |
| `WithLogArgs` | `WithLogArgs(v bool) Option` | Controls whether bind-argument values appear in statement logs. Pass `false` to log only the argument count when values may be sensitive. Redacts the log only — not observers. | `true` |
| `WithObserver` | `WithObserver(o ...Observer) Option` | Registers observers invoked around every statement on the DB and on any transaction started from it, and around its begin, commit and rollback — the seam for tracing, metrics, or audit. Multiple `WithObserver` options accumulate in registration order. Observers run independently of the log level. | none |
| `WithPool` | `WithPool(limits PoolLimits) Option` | Sizes the connection pool: at most `MaxOpen` open connections and `MaxIdle` idle ones, each closed after `MaxLifetime`, or after `MaxIdleTime` without use. A zero or negative field leaves that setting as it was. `MaxIdle` has no effect on Postgres, whose pgx pool has no idle cap. The last `WithPool` wins. | the driver's pool settings |
| `WithClock` | `WithClock(now func() time.Time) Option` | The clock of the times LiteORM writes on its own: `autocreatetime`, `autoupdatetime` and soft deletes. | the current time, in UTC |
| `WithStrictScan` | `WithStrictScan(v bool) Option` | With `true`, a read into a struct fails when a result column maps to no readable field, or a readable field has no result column. | `false` |
| `WithNullAsZero` | `WithNullAsZero(v bool) Option` | With `true`, a `NULL` read into a struct field that can't hold one sets the field to its zero value instead of failing. | `false` |
| `WithOptionalRowLocks` | `WithOptionalRowLocks(v bool) Option` | With `true`, a query with a row lock runs without the lock on SQLite, which has none, instead of failing. | `false` |

### WithLogger

Statement logging goes through `log/slog`. Because every statement logs at debug level, you see nothing until your handler is enabled for `slog.LevelDebug`. Point the option at a handler you control — a JSON/text handler for structured logs, or the colored development handler in `liteorm.org/log`.

```go
import (
	"log/slog"
	"os"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})
db, err := sqlite.Open(ctx, "app.db", liteorm.WithLogger(slog.New(h)))
```

### WithLogArgs

Bind-argument values are shown by default, which is what makes a logged statement traceable. When a statement carries secrets — a password hash, a token — pass `false` so the log records the argument count instead of the values.

```go
db, err := sqlite.Open(ctx, "app.db",
	liteorm.WithLogger(logger),
	liteorm.WithLogArgs(false), // log "3 args", never the values
)
```

This flag redacts the statement **log** only. An observer still receives the real values in `QueryEvent.Args`; redact there too if the observer forwards arguments to a sensitive sink.

### WithObserver

An observer wraps statement execution with `BeforeQuery` / `AfterQuery`. Register one or more; they compose as an onion — `BeforeQuery` in registration order, `AfterQuery` in reverse — and fire on the `*DB`, on any transaction started from it, and on a pinned handle (`RunPinned`, `sqlite.PinNative`). A context `BeforeQuery` derives covers the statement, up to `AfterQuery`; the rows are read under the caller's context.

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithObserver(metrics, tracing))
```

See [Observability](../guides/observability.md) for full metrics and tracing recipes.

### WithPool

`WithPool` sizes the backend's connection pool the same way on every backend, so pool limits need no driver-specific code:

```go
db, err := postgres.Open(ctx, dsn, liteorm.WithPool(liteorm.PoolLimits{
	MaxOpen:     20,
	MaxLifetime: 30 * time.Minute,
	MaxIdleTime: 5 * time.Minute,
}))
```

On the `database/sql` backends (SQLite, MySQL, SQL Server) the fields become `SetMaxOpenConns`, `SetMaxIdleConns`, `SetConnMaxLifetime` and `SetConnMaxIdleTime`. On Postgres, `MaxOpen`, `MaxLifetime` and `MaxIdleTime` become the pgx pool's `MaxConns`, `MaxConnLifetime` and `MaxConnIdleTime`, overriding the DSN's `pool_max_conns`, `pool_max_conn_lifetime` and `pool_max_conn_idle_time`; pgx has no cap on idle connections, so `MaxIdle` does not apply. On SQLite the fields override the pool fields of a `gosqlite.Config` passed to `OpenConfig`. A zero field keeps the setting the driver, the DSN or the config already has. Read the result back with [`db.Stats()`](../guides/performance.md#connection-pool-visibility). A backend that cannot size its pool logs a warning and keeps its default pool.

### WithClock

The `orm` package stamps `autocreatetime` and `autoupdatetime` fields and soft deletes with the current time in UTC. `WithClock` replaces that clock, to fix the time in a test, to round it, or to use another source:

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithClock(func() time.Time {
	return time.Now().UTC().Truncate(time.Second)
}))
```

`db.Now()` reads the clock, and so does `Now()` of a transaction, so the rest of your code can share it. The model's field holds the time as the function returns it, in whatever zone, cut to the digits its column keeps when it [declares them](../guides/declaring-models.md#timestamp-stamping); the instant is what the [column stores](dialects.md#times). The function may be called from several goroutines at once. Defaults the database computes (`default:CURRENT_TIMESTAMP`) use the server's clock, and statement timing in logs and observers the real one.

### Options of one backend

`mssql.WithLocation(loc *time.Location)` is for SQL Server only. It names the zone in which the database's zone-less columns hold their times, UTC without it; see [columns that hold local time](../guides/connecting.md#columns-that-hold-local-time). On another backend's handle it logs a warning and has no effect.

`postgres.WithTimestampLocation(loc *time.Location)` is its counterpart for the `TIMESTAMP` columns of a Postgres database, UTC without it too; see [TIMESTAMP columns](../guides/connecting.md#timestamp-columns).

### WithStrictScan

By default a scan reads what matches: a result column no field maps to is discarded, and a field with no result column keeps its zero value. `WithStrictScan(true)` makes both an error for every read of whole rows on the DB, on its transactions and on its pinned handles, which catches a misspelled alias in a `query.Raw`. See [strict scanning](../guides/query-raw.md#strict-scanning) for what it covers.

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithStrictScan(true))
```

### WithNullAsZero

By default a `NULL` read into a field that [can't hold one](../guides/declaring-models.md#a-struct-is-a-table), a plain `string` or `time.Time` say, is an error. `WithNullAsZero(true)` sets such a field to its zero value instead: `0`, `""`, `false`, the zero `time.Time`. It is for a program that takes over a database whose columns hold `NULL`s it never meant, such as those a schema tool added to a table that already had rows, and whose code expects the zero value there.

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithNullAsZero(true))
```

- It covers every read of whole rows on the DB, on its transactions and on its pinned handles, in both front-ends and in eager loads. Plain types, types named after them, times with a [`tz:` option](../guides/declaring-models.md#a-column-in-another-time-zone) and fields with a [codec](../guides/field-codecs.md) all read this way.
- **A foreign key read this way points at nothing.** Loading a relation skips an owner whose key is zero, as it skips one whose key is `NULL`, unless the key column is a primary key or declared `notnull`.
- The field is set, so a struct that is read into again keeps no older value.
- A field that can hold `NULL` (a pointer, a slice, a map, a `sql.Null` type, another `Scanner`) reads as it does without the option. A `Scanner` whose `Scan(nil)` returns an error can't hold one, so its field is set to the zero value.
- A read of a single column, `Pluck` or `query.Raw[string]`, still fails on a `NULL` its type can't hold: read it into a pointer or a `sql.Null` type.
- **An update writes the zero value back.** The struct no longer says that the column was `NULL`, so `Update` and `Save` of the whole struct store `0` or `""` there. That goes for a field with `default:null` too, whose zero value only an insert stores as `NULL`. Behind a unique index the second such row is then refused: any number of rows may hold `NULL`, one `""`. To leave the column alone, name the columns to write with `UpdateOnly`, or update with [`query.Update`](../guides/query-writing.md#multi-row-update-and-delete).
- **`ToNull()` writes a `NULL` back.** On such a handle an assignment sets the column of any field to `NULL`, except a key and a `notnull` column: `query.Update[User](db).Set(query.Col[string]("email").ToNull())`.

If the difference between "unknown" and zero matters to the program, leave the option off and give the field a type that holds `NULL`.

### WithOptionalRowLocks

By default `ForUpdate`, `ForNoKeyUpdate`, `ForShare`, `ForKeyShare`, `SkipLocked` and `NoWait` are an error on SQLite, which has no row locks. `WithOptionalRowLocks(true)` runs such a query there without the lock, for a program that runs on SQLite and on a server and locks a row between reading and writing it. It has no effect on the other backends.

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithOptionalRowLocks(true))
```

A read-write transaction of a local SQLite database is the only writer from its start, so nothing changes the row in between. The lock's other effects don't come with it: see [code that also runs on SQLite](../guides/concurrency.md#code-that-also-runs-on-sqlite) for what `SkipLocked` and `NoWait` mean there, before you use the option with a work queue.

## Backend connection arguments

Each backend's `Open` takes the portable options above plus a connection argument that carries the backend's own configuration: a path or a `gosqlite.Config` for SQLite; for the server backends a DSN or the driver's configuration, through `postgres.OpenConfig`, `mysql.OpenConfig` and `mssql.OpenConnector`, or LiteORM's own `mssql.Config` through `mssql.OpenConfig` (TLS, timeouts, driver flags and Postgres pool sizing are DSN parameters; `WithPool` sizes the pool on every backend). [Connecting to a database](../guides/connecting.md) lists every entry point, including the encrypted, vault and wrapped SQLite variants, and [Backends](backends.md#opening-each-backend) the DSN shapes.

On a local SQLite database (`Open`, `OpenConfig`, `OpenEncrypted`, `OpenEncryptedConfig` and the vault openers), a read-write transaction begins with `BEGIN IMMEDIATE` when `gosqlite.Config.TxLock` is empty; set it to `"deferred"` or `"exclusive"` to choose otherwise. A read-only transaction always begins deferred. See [SQLite's single-writer model](../guides/concurrency.md#sqlites-single-writer-model).

## Options of the other packages

Options that belong to one call or one type live in the package that uses them. Each set is explained in its guide:

| Option set | Passed to | Options |
| --- | --- | --- |
| `liteorm.TxOptions` | `db.BeginTx`, `liteorm.Transaction` and its `Value` and `Retry` forms | `IsoLevel`, `ReadOnly`, `Deferrable` ([transactions](../guides/transactions.md#transaction-options)) |
| `liteorm.RetryPolicy` | `liteorm.TransactionRetry` | `MaxAttempts`, `Backoff` ([retrying](../guides/transactions.md#retrying-on-contention)) |
| `orm.MigrateOption` | `orm.AutoMigrate`, `orm.AutoMigrateAll` | `WithForeignKeys` ([foreign keys](../guides/migrations.md#foreign-key-constraints-opt-in)), `WithMissingForeignKeys` ([on a table that exists](../guides/indexes-constraints.md#constraints-on-a-table-that-exists)) · `WithReplaceChangedIndexes`, `WithChangedIndexReport` ([changed indexes](../guides/migrations.md#changed-indexes)) · `WithPreviousTableNames` ([renaming a table](../guides/migrations.md#renaming-a-models-table)) · `WithLOBChunkSize`, `WithLOBCompression`, `WithLOBDedup` ([large objects](../guides/large-objects.md#per-database-overrides-operator-flags)) |
| `orm.LoadOption` | `Repo.Preload`, `orm.Load`, `orm.LoadPath`, `Preloader.With` | `LoadWhere`, `LoadOrderBy`, `LoadIncludeDeleted` ([loading a relation](../guides/associations.md#loading-a-relation)) |
| `orm.SearchIndex` methods | a model's `SearchIndexes()` | `WithName`, `WithSync`, `WithTokenizer`, `WithPrefix`, `WithDetail`, `WithWeights`, `WithMetric`, `WithEncoding` ([search indexes](../guides/sqlite-search.md#declaring-indexes-method-or-tags)) |
| `migrate.Option` | `migrate.New` | `WithLedgerTable`, `WithRetryPolicy`, `WithNewerVersionAllowed` ([the migration runner](../guides/migrations.md#the-migration-runner)) |
| `migrate.GoOption` | `migrate.NewGoMigrator` | `WithHistoryTable`, `WithInitialSchema`, `WithUnknownNamesAllowed` ([migrations in Go](../guides/migrations.md#migrations-in-go)) |
| `devlog.Options` | `devlog.NewHandler` | `Level`, `NoColor`, `SlowThreshold`, `AbsPath` ([logging](../guides/logging.md#colored-development-output)); the `NO_COLOR` environment variable turns color off too |
| `lob.ObjectOption` | `lob.OpenWriter`, `lob.WriteFrom`, `lob.Truncate` and the `Tx` forms | `WithCompression`, `WithRetention` ([large objects](../guides/large-objects.md#more-operations)) |
| `lob.VersionOption` | `lob.NewVersion` | `WithLabel` ([large objects](../guides/large-objects.md#more-operations)) |
| `search.FusionOption` | `search.Hybrid`, `Searcher.Hybrid` | `WithFusionK`, `WithFusionWeights` ([low-level search](../guides/sqlite-search.md#low-level-building-blocks)) |
| `search.CorrectOption` | `Spellfix` corrections | `WithCorrectDistance`, `WithCorrectLimit` ([fuzzy correction](../guides/sqlite-search.md#fuzzy-correction-with-spellfix1)) |
| `changeset.ApplyOption` | `changeset.Apply` | `WithConflictHandler`, `WithTableFilter` ([applying a changeset](../guides/sqlite-changeset.md#applying-a-changeset)) |
| `vault.Options` | `vault.OpenConfig`, `vault.OpenSnapshotConfig` | compression level, keys, recipients, `Authenticate` ([vault](../guides/vault.md)) |

Naming is the one process-wide setting: `orm.UseNamingStrategy` and `orm.RegisterPlural`, called once at startup before any model is used (see [conventions](../guides/conventions.md)).

## Reading configuration back

The constructed `*liteorm.DB` exposes what it was configured with, which is handy in middleware and tests:

```go
db.Logger()   // the *slog.Logger in use
db.LogArgs()  // the WithLogArgs setting (true by default)
db.StrictScan() // the WithStrictScan setting (false by default)
db.NullAsZero() // the WithNullAsZero setting (false by default)
db.OptionalRowLocks() // the WithOptionalRowLocks setting (false by default)
db.Now()      // the current time of the WithClock clock
db.Dialect()  // the backend's dialect
db.Observers() // the registered observers
db.Querier()  // the backend itself, to type-assert for a capability

stats, ok := db.Stats() // the connection pool's state; ok is false for a backend that exposes none
err := db.Ping(ctx)     // one round trip to the database, for a health check
```

A transaction started from the DB (a `*liteorm.Tx`) carries the same logger, clock, `LogArgs`, `StrictScan`, `NullAsZero` and `OptionalRowLocks` settings, and observers, so statements inside a transaction log, are observed and scan identically; it reports them through the same `Logger()`, `LogArgs()`, `StrictScan()`, `NullAsZero()`, `OptionalRowLocks()`, `Now()` and `Dialect()` methods.

## See also

- [Backends](backends.md) — per-backend `Open`, DSN shapes, and the capability matrix.
- [Connecting to a database](../guides/connecting.md) — opening a database step by step.
- [Observability](../guides/observability.md) — metrics and tracing through `WithObserver`.
- [Logging](../guides/logging.md) — the `log/slog` statement log and `WithLogArgs` redaction.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org).
