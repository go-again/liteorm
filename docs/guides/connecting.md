# Connecting to a database

Every LiteORM program starts by opening a database. Each backend lives in its own `liteorm.org/dialect/...` package and exposes an `Open` that returns a `*liteorm.DB` — the [session](context-session.md) that both the [query](query.md) and [orm](orm.md) front-ends accept. This page covers how to open each backend, the DSN shapes, in-memory SQLite, and passing options at open time; for the option catalog see [Configuration](../reference/configuration.md), and for the per-backend capability matrix see [Backends](../reference/backends.md).

## The shape of Open

Every backend returns the same `*liteorm.DB`, so the rest of your code is identical no matter which one you opened. SQLite takes a filesystem path and no context; the network backends take a `context.Context` and a DSN string:

```go
var db *liteorm.DB
var err error

// one of:
db, err = sqlite.Open("app.db")                          // path (or ":memory:")
db, err = postgres.Open(ctx, "postgres://…")             // DSN
db, err = mysql.Open(ctx, "user:pass@tcp(host:3306)/db") // DSN
db, err = mssql.Open(ctx, "sqlserver://…")               // DSN
```

Always `defer db.Close()` once you have a handle, and check the error. Every backend connects before `Open` returns: Postgres, MySQL and SQL Server ping the server, a local SQLite open applies its pragmas on a first connection, and a remote [quicSQL](#remote-quicsql) DSN runs a first statement on the server. So a bad DSN, wrong credentials, an unreachable server or an unopenable file is an error from `Open`, not from the first query. `sqlite.WrapDB`, which adapts a `*sql.DB` you opened yourself, does not connect.

## SQLite

The SQLite backend wraps the pure-Go driver [gosqlite.org](https://pkg.go.dev/gosqlite.org) — no cgo, so you cross-compile with plain `go build` and ship static binaries. `Open` applies a production pragma preset (WAL, a busy timeout, foreign keys on) and takes a filesystem path:

```go
import "liteorm.org/dialect/sqlite"

db, err := sqlite.Open("app.db")
if err != nil {
	log.Fatal(err)
}
defer db.Close()
```

For full control over the underlying driver — a custom VFS, your own pragmas, connection pooling — pass a `gosqlite.Config` to `OpenConfig`:

```go
db, err := sqlite.OpenConfig(cfg) // cfg is a gosqlite.Config
```

To open a database that is encrypted at rest, use `sqlite.OpenEncrypted(path, key)` with a 32-byte key; see [Encryption](encryption.md) for cipher choice and key handling.

### In-memory databases

Pass `":memory:"` as the path for an in-process database that lives as long as the handle. Every pooled connection of that handle shares it, a second `Open(":memory:")` gets its own empty database, and `Close` releases it. It needs no file, enforces foreign keys and waits on a busy lock like a file database, and is the fast, isolated default for tests:

```go
db, err := sqlite.Open(":memory:")
```

See [Testing](testing.md) for the one-database-per-test pattern built on this.

### Remote (quicSQL)

The same backend can connect to a remote SQLite server — [quicSQL](https://quicsql.net) — instead of a local file. Any `scheme://` DSN other than `file:` opens remote; blank-import the driver once to register the `quicsql://` scheme:

```go
import _ "quicsql.net/client/sqldriver"

db, err := sqlite.Open("quicsql://host:7777/app?transport=h2&token=…")
```

Your models and queries are unchanged. See [Remote SQLite with quicSQL](quicsql.md) for mTLS / keyring auth (`sqlite.WrapDB`) and which features work over the wire.

## Postgres

The Postgres backend runs over the native pgx API (pgxpool), giving the binary protocol scan path rather than a `database/sql` wrapper. The DSN is a libpq connection string or URL, as accepted by pgx:

```go
import "liteorm.org/dialect/postgres"

db, err := postgres.Open(ctx, "postgres://user:pass@host:5432/dbname?sslmode=disable")
```

See [Postgres features](postgres.md) for LISTEN/NOTIFY, typed JSONB and array predicates, and bulk insert with `CopyFrom`.

## MySQL

The MySQL backend runs over go-sql-driver/mysql via `database/sql`. The DSN is the go-sql-driver format — include `parseTime=true` so `time.Time` columns scan correctly:

```go
import "liteorm.org/dialect/mysql"

db, err := mysql.Open(ctx, "user:pass@tcp(host:3306)/dbname?parseTime=true")
```

`Open` always turns on the driver's `clientFoundRows` option, and overrides `clientFoundRows=false` in the DSN: a write's rows affected is the number of rows it matched, counting a row rewritten with its current values, as on every other backend. LiteORM depends on that count, so an `Update` of an unchanged row succeeds rather than returning `liteorm.ErrNoRows`.

## SQL Server

The SQL Server backend runs over go-mssqldb via `database/sql`. The DSN is a `sqlserver://` URL:

```go
import "liteorm.org/dialect/mssql"

db, err := mssql.Open(ctx, "sqlserver://user:pass@host:1433?database=dbname")
```

## Passing options at open time

Every `Open` variant takes a trailing `...liteorm.Option`, so cross-cutting concerns are configured the same way on every backend. The common ones attach a logger, attach an [observer](observability.md), or keep bound argument values out of the statement log:

```go
db, err := sqlite.Open("app.db",
	liteorm.WithLogger(slog.Default()), // slog statement logging
	liteorm.WithObserver(metrics),      // one seam around every statement
	liteorm.WithSQLArgs(false),         // log the argument count, not the values
)
```

These options apply to the connection and to every transaction opened from it. The full list of open-time and DB options, with their effects, is in [Configuration](../reference/configuration.md).

## Where to next

- [Configuration](../reference/configuration.md) — every open-time option and its effect.
- [Backends](../reference/backends.md) — DSN shapes and the per-dialect capability matrix.
- [Query or ORM?](query-or-orm.md) — pick a front-end for the handle you just opened.
- [Context & session](context-session.md) — how `*DB` and a transaction both act as a `Session`.
