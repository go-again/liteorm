# Configuration

LiteORM is configured at `Open` time — there is no global default DB and no config file. Every backend's `Open` takes the same variadic `liteorm.Option` values, plus a backend-specific connection argument (a path, a DSN, or a config struct). This page catalogs the portable options and the per-backend config objects; for how to open each backend see [Backends](backends.md), and for the observability options in depth see [Observability](../guides/observability.md) and [Logging](../guides/logging.md).

## Open-time options

The options are functions of type `liteorm.Option`. They are portable — the same three work on every backend, because each backend's `Open` forwards them to `liteorm.New`.

| Option | Signature | Effect | Default |
| --- | --- | --- | --- |
| `WithLogger` | `WithLogger(l *slog.Logger) Option` | Sets the `slog.Logger` for statement logging. Every statement logs at debug level, so logging is silent unless `l` is enabled for `slog.LevelDebug`. A `nil` logger is replaced with a discard handler. | `slog.Default()` |
| `WithSQLArgs` | `WithSQLArgs(v bool) Option` | Controls whether bind-argument values appear in statement logs. Pass `false` to log only the argument count when values may be sensitive. Redacts the log only — not observers. | `true` |
| `WithObserver` | `WithObserver(o ...Observer) Option` | Registers observers invoked around every statement on the DB and on any transaction started from it — the seam for tracing, metrics, or audit. Multiple `WithObserver` options accumulate in registration order. Observers run independently of the log level. | none |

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
db, err := sqlite.Open("app.db", liteorm.WithLogger(slog.New(h)))
```

### WithSQLArgs

Bind-argument values are shown by default, which is what makes a logged statement traceable. When a statement carries secrets — a password hash, a token — pass `false` so the log records the argument count instead of the values.

```go
db, err := sqlite.Open("app.db",
	liteorm.WithLogger(logger),
	liteorm.WithSQLArgs(false), // log "3 args", never the values
)
```

This flag redacts the statement **log** only. An observer still receives the real values in `QueryEvent.Args`; redact there too if the observer forwards arguments to a sensitive sink.

### WithObserver

An observer wraps statement execution with `BeforeQuery` / `AfterQuery`. Register one or more; they compose as an onion — `BeforeQuery` in registration order, `AfterQuery` in reverse — and fire on both the `*DB` and any transaction started from it.

```go
db, err := sqlite.Open("app.db", liteorm.WithObserver(metrics, tracing))
```

See [Observability](../guides/observability.md) for full metrics and tracing recipes.

## Backend connection arguments

Each backend's `Open` takes the portable options above plus a connection argument. That argument is the per-backend configuration surface — for the SQL databases it is a DSN string, and for SQLite it is a path or a `gosqlite.Config`.

| Backend | Entry point | Connection argument |
| --- | --- | --- |
| SQLite | `sqlite.Open(path string, opts ...liteorm.Option)` | A filesystem path, or `":memory:"` for one in-memory database per handle. Applies the production pragma preset (WAL for a file, busy timeout, foreign keys on). |
| SQLite (full config) | `sqlite.OpenConfig(cfg gosqlite.Config, opts ...liteorm.Option)` | A full `gosqlite.Config` for a custom VFS, non-default pragmas, or pool sizing. |
| SQLite (encrypted) | `sqlite.OpenEncrypted(path string, key []byte, opts ...liteorm.Option)` | A path plus a 32-byte key (Adiantum at rest). See [Encryption](../guides/encryption.md). |
| Postgres | `postgres.Open(ctx context.Context, dsn string, opts ...liteorm.Option)` | A libpq connection string or URL, as accepted by pgx. |
| MySQL | `mysql.Open(ctx context.Context, dsn string, opts ...liteorm.Option)` | A go-sql-driver/mysql DSN. `Open` pings before returning. |
| MSSQL | `mssql.Open(ctx context.Context, dsn string, opts ...liteorm.Option)` | A `sqlserver://…` URL or ADO connection string. `Open` pings before returning. |

The SQL backends take their driver configuration inside the DSN — pool sizing, TLS, timeouts, and driver flags are all DSN query parameters, so there is no separate config struct to pass. SQLite is the exception: `OpenConfig` accepts a `gosqlite.Config` when you need a custom VFS or explicit pragma/pool control that a path alone cannot express.

```go
import (
	gosqlite "gosqlite.org"
	"liteorm.org/dialect/sqlite"
)

db, err := sqlite.OpenConfig(gosqlite.Config{
	Path:    "app.db",
	Pragmas: gosqlite.RecommendedPragmas(),
}, liteorm.WithLogger(logger))
```

## Reading configuration back

The constructed `*liteorm.DB` exposes what it was configured with, which is handy in middleware and tests:

```go
db.Logger()   // the *slog.Logger in use
db.LogArgs()  // the WithSQLArgs setting (true by default)
db.Dialect()  // the backend's dialect
```

A transaction started from the DB carries the same logger, `LogArgs` setting, and observers, so statements inside a transaction log and are observed identically.

## See also

- [Backends](backends.md) — per-backend `Open`, DSN shapes, and the capability matrix.
- [Connecting to a database](../guides/connecting.md) — opening a database step by step.
- [Observability](../guides/observability.md) — metrics and tracing through `WithObserver`.
- [Logging](../guides/logging.md) — the `log/slog` statement log and `WithSQLArgs` redaction.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org).
