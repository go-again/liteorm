# Security

LiteORM is built so the safe path is the default one: every value you filter, insert, or update is sent to the database as a bound parameter, never spliced into SQL text. This guide collects the security-relevant guarantees and controls in one place — parameterized SQL, encryption in transit and at rest, locking down the [studio](studio.md), auditing writes, and keeping secrets out of your logs.

## SQL is always parameterized

User values are always bound: every value you filter on, insert, or update travels as a bind argument, never in the statement text. The only values the SQL generator writes into the text are ones it controls — `LIMIT`/`OFFSET` row counts, rendered from Go integers, and the `default:` literals from your model tags in DDL. Typed predicates, builder clauses, and repository writes all emit `?` placeholders; `internal/sqlgen` renumbers those placeholders to the dialect's form (`$1` on Postgres, `?` on SQLite/MySQL, `@p1` on SQL Server) in one pass at build time, and the values travel separately as bind arguments. A predicate like `query.Col[string]("email").Eq(userInput)` renders `"email" = ?` with `userInput` bound out of band — no code path concatenates a string value into the query, so classic string injection has nothing to attack.

```go
// The value never touches the SQL text — it is a bind parameter.
users, err := query.Select[User](db).
	Filter(query.Col[string]("email").Eq(untrustedInput)).
	All(ctx)
// → SELECT ... FROM "users" WHERE "email" = ?   args=[untrustedInput]
```

Identifiers are handled separately and safely: table and column names are quoted through the dialect's `QuoteIdent`, and typed predicates validate the column against the model's fields at build time — an unknown column is a build error, not a malformed query. You reference columns by the names your struct declares, not by interpolating strings.

### The escape hatches still bind their args

`Where("frag", args...)`, `Having`, join `ON` conditions, `query.Raw[T]` and `query.RawWithMarkers[T]` let you drop to raw SQL. These still pass `args` as bind parameters — the safe way to include a value is a placeholder plus the value in `args`, exactly as with a typed predicate. Builder fragments take `?` markers on every backend (the builder renumbers them); `query.Raw[T]` sends its SQL untouched, so it takes the target dialect's placeholders (`$1` on Postgres, `@p1` on SQL Server, `?` on SQLite and MySQL). `query.RawWithMarkers[T]` and `query.ExecWithMarkers` take a whole statement with `?` markers and refuse one whose markers are not as many as its arguments:

```go
// Safe: the value is a bound argument.
query.Select[Product](db).Where("price > ?", limit)

// Unsafe: never build a fragment by concatenating a value into the string.
query.Select[Product](db).Where(fmt.Sprintf("price > %d", limit)) // don't do this
```

The rule is simple: fragment text is a constant you write, values go in `args`. Reserve raw fragments for SQL the typed builder can't express, and keep untrusted input out of the fragment string.

## Encryption in transit

The server backends take TLS settings in the DSN, and none of their drivers verifies the server's certificate unless the DSN asks for it. For a database reached over a network you don't fully control, turn on verified TLS:

| Backend | DSN setting | Driver default |
|---|---|---|
| Postgres (pgx) | `sslmode=verify-full`: TLS, with the certificate chain and host name checked. Add `sslrootcert=/path/ca.pem` for a private CA. | `prefer`: tries TLS without checking the certificate, and falls back to plaintext if the server refuses it. `require` also skips the certificate check. |
| MySQL (go-sql-driver) | `tls=true`: TLS, verified against the system roots. For a private CA, register a `*tls.Config` with the driver's `RegisterTLSConfig` (`github.com/go-sql-driver/mysql`) and name it in `tls=`. | `false`: no TLS. `skip-verify` and `preferred` encrypt without verifying, and `preferred` falls back to plaintext. |
| SQL Server (go-mssqldb) | `encrypt=true`: the whole session is encrypted and, because `encrypt` is set, the certificate is verified (`TrustServerCertificate` defaults to `false`). `encrypt=strict` uses TDS 8.0. Add `certificate=/path/ca.pem` for a private CA. | No `encrypt`: only the login packet is encrypted, and the certificate is not checked. |

```go
pg, err := postgres.Open(ctx, "postgres://app:secret@db.example.com:5432/app?sslmode=verify-full")
my, err := mysql.Open(ctx, "app:secret@tcp(db.example.com:3306)/app?tls=true")
ms, err := mssql.Open(ctx, "sqlserver://app:secret@db.example.com:1433?database=app&encrypt=true")
```

DSNs in these docs that set `sslmode=disable` or `encrypt=disable` are for a local development server, such as a database in a container on your own machine; don't copy them to a remote host. `TrustServerCertificate=true` (SQL Server) and `tls=skip-verify` (MySQL) turn verification off and are equally for local development only.

A CA certificate that is embedded in the program, or credentials fetched for each connection, don't fit in a DSN: open with the driver's configuration instead (see [opening from a driver configuration](connecting.md#opening-from-a-driver-configuration)).

## Encryption at rest

For SQLite, LiteORM opens a transparent, page-level encrypted database: pass a key at open time and every page on disk is ciphertext. The whole file is encrypted, the key is a secret you source from a key-management service, and a wrong key fails rather than returning garbage.

```go
db, err := sqlite.OpenEncrypted(ctx, "app.db", key) // key is a 32-byte []byte
```

See [At-rest encryption](encryption.md) for cipher choice (Adiantum / AES-XTS), key derivation, and constraints. That page also draws the line between whole-database encryption, the [vault](vault.md) for encrypting selected values, and [field codecs](field-codecs.md) for encrypting a single column — pick the narrowest layer that meets your requirement.

## Lock down the studio

The embedded [studio](studio.md) is an admin surface with a raw-SQL escape hatch and no authentication of its own: mount its `http.Handler` behind the auth middleware you already run, and narrow it with read-only and no-SQL options or a compile-time read-only build; see [Mount it safely](studio.md#mount-it-safely).

## Audit trails

Every statement LiteORM runs passes through the `Observer` seam, which makes it the natural place to build an audit log. `BeforeQuery` / `AfterQuery` receive a `QueryEvent` carrying the operation, SQL, bind arguments, duration, rows affected, and error — register an observer with `WithObserver` and record what you need:

```go
type auditor struct{ sink AuditSink }

func (a auditor) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	return ctx
}
func (a auditor) AfterQuery(ctx context.Context, ev *liteorm.QueryEvent) {
	if ev.Op == liteorm.OpExec { // an INSERT/UPDATE/DELETE/DDL
		a.sink.Record(ctx, ev.SQL, ev.Rows, ev.Err)
	}
}

db, _ := sqlite.Open(ctx, "app.db", liteorm.WithObserver(auditor{sink: mySink}))
```

`QueryEvent.Args` always carries the real bind values (redaction applies to the statement *log*, not to observers), so an observer that forwards them to an audit sink must redact sensitive fields itself. See [observability](observability.md) for the full observer contract.

For a row-level, replayable trail on SQLite specifically, [changesets](sqlite-changeset.md) capture the exact before/after of every changed row over a unit of work — invertible for undo and concatenable for a durable audit or one-way replication stream, independent of your application logging.

## Keep secrets out of logs

Statement logging writes every statement at debug level, with its bind argument values. With the default logger, `slog.Default()`, nothing is written until debug is enabled, for example with `slog.SetLogLoggerLevel(slog.LevelDebug)` or a handler you pass with `liteorm.WithLogger`. Once debug is on, every value a statement binds is in the log: passwords, tokens, personal data. Values are bounded, not redacted. A `string` over 256 bytes is cut to a preview and a `[]byte` over 256 bytes is replaced with its length, so a shorter secret is logged whole. To log only the number of arguments, open the database with `liteorm.WithLogArgs(false)`:

```go
db, err := postgres.Open(ctx, dsn,
	liteorm.WithLogger(logger),
	liteorm.WithLogArgs(false), // log the argument count, never the values
)
```

The option covers the statement log only. A query observer always receives the real values in `QueryEvent.Args`, so an observer that forwards arguments to a tracing, metrics or audit sink must redact sensitive values itself; see [argument values and secrets](logging.md#argument-values-and-secrets).

## See also

- [Connecting](connecting.md) — DSNs and driver settings for each backend.
- [At-rest encryption](encryption.md) — whole-database encryption, cipher and key handling.
- [Statement logging](logging.md) — argument redaction and value bounding.
- [Studio](studio.md) — mounting the admin GUI behind auth, read-only and no-SQL modes.
- [Observability](observability.md) — the `Observer` seam behind audit and tracing.
- [Changesets](sqlite-changeset.md) — row-level capture for audit, replication, and undo.
