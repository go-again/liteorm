# Statement logging & debugging

LiteORM logs every executed SQL statement so that during development you can watch the queries go by and trace each one back to the line of Go that issued it. Each log event carries the SQL, the bind arguments, how long it took, the rows affected (for writes), the originating source location, and the error if any. A query is timed up to its first row, and an error met after that goes to the caller only.

Logging goes through a standard `*slog.Logger`, so you pick the output: a colored, human-readable handler for development, or any structured handler (JSON, text, or an OpenTelemetry bridge) for production. Statement events are emitted at `slog.LevelDebug`, so **logging is silent unless the logger is enabled for debug** — with no debug logger and no [observer](observability.md) registered, a statement isn't timed or logged at all.

## Colored development output

The `liteorm.org/log` package is a ready-made handler tuned for SQL: one line per statement, colored by speed (green) / slow (yellow) / error (red), with the SQL, args, rows, and the `file:line` that issued it.

```go
import (
	"log/slog"
	"os"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	devlog "liteorm.org/log"
)

db, _ := sqlite.Open(ctx, "app.db", liteorm.WithLogger(slog.New(devlog.NewHandler(os.Stderr, nil))))
```

Output looks like:

```
15:04:05.123 [liteorm] 35µs  INSERT INTO "widgets" ("name", "price") VALUES (?, ?) RETURNING "id" args=["Gear", 500] (examples/blog/main.go:58)
15:04:05.123 [liteorm] 14µs  SELECT "widgets"."id", "widgets"."name" FROM "widgets" WHERE "price" > ? args=[300] (examples/blog/main.go:60)
```

The `(examples/blog/main.go:58)` is the exact line in *your* code that ran the statement, shown **relative to the working directory** so it's short and clickable. Each bind value is delimited and strings are quoted (`args=["Gear", 500]`), so a value that contains spaces is never ambiguous. Configure the handler with `devlog.Options`:

```go
slog.New(devlog.NewHandler(os.Stderr, &devlog.Options{
	Level:         slog.LevelDebug,        // the floor, any slog.Leveler (nil means debug); slog.LevelInfo hides statements
	NoColor:       false,                  // true turns ANSI color off (it is also off when NO_COLOR is set)
	SlowThreshold: 200 * time.Millisecond, // statements at/over this are highlighted yellow (zero means 200ms, negative turns it off)
	AbsPath:       false,                  // true prints the absolute caller path instead of the working-dir-relative one
}))
```

Every field's zero value is its default, so `&devlog.Options{}` behaves exactly like `nil`, and you set only the fields you want to change. Statement logs are emitted at debug, so `Level: slog.LevelInfo` hides them while still printing your own info records; pass a `*slog.LevelVar` to change the floor at run time. Color is on by default and disabled automatically when the `NO_COLOR` environment variable is set. The caller path is relative by default; set `AbsPath: true` to print the absolute path (the structured `caller` attribute below is always absolute).

The handler keeps the attributes you attach to the logger. Attributes from `logger.With(...)`, and any record attributes other than the statement fields it renders itself, are appended to the line as `key=value`, and `logger.WithGroup("db")` prefixes the keys after it (`db.pool=main`):

```go
lg := slog.New(devlog.NewHandler(os.Stderr, nil)).With("req", reqID)
db, _ := sqlite.Open(ctx, "app.db", liteorm.WithLogger(lg))
// 15:04:05.123 [liteorm] 14µs  SELECT … args=[300] req=42 (examples/blog/main.go:60)
```

## Structured logs (JSON / text)

For machine-readable logs, pass any standard slog handler — LiteORM emits the same events through it:

```go
jsonLog := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug}))
db, _ := sqlite.Open(ctx, "app.db", liteorm.WithLogger(jsonLog))
```

```json
{"level":"DEBUG","msg":"liteorm.query","sql":"SELECT count(*) FROM widgets","dur":16958,"args":null,"caller":"/home/me/app/main.go:75"}
```

The structured `caller` is the absolute path (unambiguous for machine consumption); the colored handler is the one that shortens it for humans.

The event uses the message strings `liteorm.query` / `liteorm.exec`, and `liteorm.begin` / `liteorm.commit` / `liteorm.rollback` for the steps of a transaction, and the attribute keys `sql`, `args`, `dur`, `rows`, `caller`, `err` — all exported as constants (`liteorm.MsgQuery`, `liteorm.AttrSQL`, …) so a custom slog handler can match and format them. An observer event's `Op.Message()` returns the matching message string.

## Turning logging on and off

Logging is purely level-gated:

- **On** — give LiteORM a logger enabled for `slog.LevelDebug` (the `devlog` handler is at debug by default; for a standard handler set `Level: slog.LevelDebug`).
- **Off** — use any logger above debug (the default `slog.Default()` is at info, and `devlog` takes `Level: slog.LevelInfo`), and statements are not logged. They are still timed when an [observer](observability.md) is registered, since the observer receives the duration; with neither, nothing is measured.

So a common pattern is to enable debug logging via a flag or env var:

```go
var lg *slog.Logger
if os.Getenv("APP_DEBUG") != "" {
	lg = slog.New(devlog.NewHandler(os.Stderr, nil))
} else {
	lg = slog.New(slog.NewJSONHandler(os.Stderr, nil)) // info+ only
}
db, _ := sqlite.Open(ctx, "app.db", liteorm.WithLogger(lg))
```

## Argument values and secrets

By default the bind argument *values* are logged — that is what makes a statement traceable and reproducible. If some statements carry secrets and you log at debug in a sensitive environment, redact the values (only the count is logged) with `liteorm.WithLogArgs(false)`:

```go
db, _ := sqlite.Open(ctx, "app.db", liteorm.WithLogger(slog.New(devlog.NewHandler(os.Stderr, nil))), liteorm.WithLogArgs(false))
```

Large bind values are bounded automatically: a `string` over 256 bytes is truncated to a preview with a byte-count marker, and a `[]byte` over 256 bytes is replaced with a `<N bytes>` summary — so a statement that binds a multi-megabyte blob or text never dumps the whole payload into the log. One consequence for a custom slog handler: an over-cap `[]byte` arrives as that summary *string*, not as `[]byte`, so don't assume blob args keep their Go type. Streamed large-object content never appears at all — an `orm.LOB` field binds an id, not the bytes.

`WithLogArgs(false)` redacts the statement log only. A [query observer](observability.md) always receives the real `QueryEvent.Args`, so an observer that forwards arguments to a tracing, metrics or audit sink must redact sensitive values itself.

## What gets logged

Statements run through a `liteorm.Session` (a `*DB` or a transaction) are logged — that covers both the `query` and `orm` front-ends and raw `Exec`/`Query`/`query.Raw`, including statements inside a transaction. So is each begin, commit and rollback, with the time it took: `BEGIN`, `COMMIT` and `ROLLBACK`, or `SAVEPOINT`, `RELEASE SAVEPOINT` and `ROLLBACK TO SAVEPOINT` for a nested transaction (see [observability](observability.md#transactions)). A connection pinned with `sqlite.PinNative` (for SESSION/changeset capture) inherits the database's logger and `WithLogArgs` setting, so its statements log identically.

What is *not* logged: statements that run below the session layer, which are the rollback a backend does by itself when the context of a transaction ends and, on Postgres, `LISTEN`/`UNLISTEN` and the `CopyFrom` bulk path. These carry no bind values, so the cap and redaction never apply to them. Runnable demonstration: [`examples/logging`](../../examples/logging).
