# Configuration

LiteORM is configured at `Open` time — there is no global default DB and no config file. Every backend's `Open` takes the same variadic `liteorm.Option` values, plus a backend-specific connection argument (a path, a DSN, or a config struct). This page catalogs the portable options and the per-backend config objects; for how to open each backend see [Backends](backends.md), and for the observability options in depth see [Observability](../guides/observability.md) and [Logging](../guides/logging.md).

## Open-time options

The options are functions of type `liteorm.Option`. They are portable — the same four work on every backend, because each backend's `Open` forwards them to `liteorm.New`.

| Option | Signature | Effect | Default |
| --- | --- | --- | --- |
| `WithLogger` | `WithLogger(l *slog.Logger) Option` | Sets the `slog.Logger` for statement logging. Every statement logs at debug level, so logging is silent unless `l` is enabled for `slog.LevelDebug`. A `nil` logger is replaced with a discard handler. | `slog.Default()` |
| `WithLogArgs` | `WithLogArgs(v bool) Option` | Controls whether bind-argument values appear in statement logs. Pass `false` to log only the argument count when values may be sensitive. Redacts the log only — not observers. | `true` |
| `WithObserver` | `WithObserver(o ...Observer) Option` | Registers observers invoked around every statement on the DB and on any transaction started from it — the seam for tracing, metrics, or audit. Multiple `WithObserver` options accumulate in registration order. Observers run independently of the log level. | none |
| `WithPool` | `WithPool(maxOpen, maxIdle int, maxLifetime time.Duration) Option` | Sizes the connection pool: at most `maxOpen` open connections, at most `maxIdle` idle ones, each closed after `maxLifetime`. A zero or negative value leaves that setting as it was. `maxIdle` has no effect on Postgres, whose pgx pool has no idle cap. The last `WithPool` wins. | the driver's pool settings |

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

An observer wraps statement execution with `BeforeQuery` / `AfterQuery`. Register one or more; they compose as an onion — `BeforeQuery` in registration order, `AfterQuery` in reverse — and fire on both the `*DB` and any transaction started from it. A context `BeforeQuery` derives covers the statement, up to `AfterQuery`; the rows are read under the caller's context.

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithObserver(metrics, tracing))
```

See [Observability](../guides/observability.md) for full metrics and tracing recipes.

### WithPool

`WithPool` sizes the backend's connection pool the same way on every backend, so pool limits need no driver-specific code:

```go
db, err := postgres.Open(ctx, dsn, liteorm.WithPool(20, 5, 30*time.Minute))
```

On the `database/sql` backends (SQLite, MySQL, SQL Server) the three values become `SetMaxOpenConns`, `SetMaxIdleConns` and `SetConnMaxLifetime`. On Postgres, `maxOpen` and `maxLifetime` become the pgx pool's `MaxConns` and `MaxConnLifetime`, overriding the DSN's `pool_max_conns` and `pool_max_conn_lifetime`; pgx keeps released connections idle up to the maximum and closes them after `pool_max_conn_idle_time`, so `maxIdle` does not apply. On SQLite the values override the pool fields of a `gosqlite.Config` passed to `OpenConfig`. A zero value keeps the setting the driver, the DSN or the config already has. Read the result back with `db.Stats()`. A backend that cannot size its pool logs a warning and keeps its default pool.

## Backend connection arguments

Each backend's `Open` takes the portable options above plus a connection argument that carries the backend's own configuration: a path or a `gosqlite.Config` for SQLite, a DSN for the server backends (TLS, timeouts, driver flags and Postgres pool sizing are DSN parameters; `WithPool` sizes the pool on every backend). [Connecting to a database](../guides/connecting.md) lists every entry point, including the encrypted, vault and wrapped SQLite variants, and [Backends](backends.md#opening-each-backend) the DSN shapes.

On a local SQLite database (`Open`, `OpenConfig`, `OpenEncrypted`, `OpenEncryptedConfig` and the vault openers), a read-write transaction begins with `BEGIN IMMEDIATE` when `gosqlite.Config.TxLock` is empty; set it to `"deferred"` or `"exclusive"` to choose otherwise. A read-only transaction always begins deferred. See [SQLite's single-writer model](../guides/concurrency.md#sqlites-single-writer-model).

## Reading configuration back

The constructed `*liteorm.DB` exposes what it was configured with, which is handy in middleware and tests:

```go
db.Logger()   // the *slog.Logger in use
db.LogArgs()  // the WithLogArgs setting (true by default)
db.Dialect()  // the backend's dialect
```

A transaction started from the DB (a `*liteorm.BoundTx`) carries the same logger, `LogArgs` setting, and observers, so statements inside a transaction log and are observed identically; it reports them through the same `Logger()`, `LogArgs()` and `Dialect()` methods.

## See also

- [Backends](backends.md) — per-backend `Open`, DSN shapes, and the capability matrix.
- [Connecting to a database](../guides/connecting.md) — opening a database step by step.
- [Observability](../guides/observability.md) — metrics and tracing through `WithObserver`.
- [Logging](../guides/logging.md) — the `log/slog` statement log and `WithLogArgs` redaction.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org).
