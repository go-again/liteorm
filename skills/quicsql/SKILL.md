---
name: quicsql
description: Use when connecting liteorm to a remote quicSQL server (quicsql.net) instead of a local SQLite file — the sqlite.Open "quicsql://" DSN, sqlite.WrapDB for mTLS/keyring auth, and which SQLite features work over the wire.
---

# Remote SQLite with quicSQL

quicSQL (`quicsql.net`) is a remote SQLite **server**. liteorm reaches it through the ordinary `liteorm.org/dialect/sqlite` backend — same models, same `query`/`orm` API, same normalized errors — by opening a `quicsql://` DSN instead of a file path. Local (in-process, via `gosqlite.org`) and remote share one dialect; only the DSN differs.

## Connect

`sqlite.Open` dispatches by DSN shape: a bare path / `:memory:` / `file:` URI is in-process; a DSN that starts with any other URL scheme is remote (a path that only contains `://`, such as `./a://b.db`, is local). Add the client with `go get quicsql.net` and blank-import its driver once to register the scheme.

```go
import (
    _ "quicsql.net/client/sqldriver" // registers the quicsql:// scheme
    "liteorm.org/dialect/sqlite"
)

db, err := sqlite.Open(ctx, "quicsql://host:7777/app?transport=h2&token=…")
```

`Open` runs a first statement on the server, so an unreachable server or a bad token fails `Open`. Then everything is the normal SQLite backend: `orm.AutoMigrateAll`, `orm.Repo`, the `query` builder, transactions (SAVEPOINT-nested `Begin`), introspection, and migrations run server-side; constraint errors normalize to `liteorm.ErrUnique` etc.

## mTLS / keyring: WrapDB

A DSN can't carry an mTLS cert or ed25519 keyring. Build the `*sql.DB` with the quicSQL client and wrap it:

```go
// qc is a *client.Client from quicsql.net/client; "app" is the database name on the server.
db := sqlite.WrapDB(sql.OpenDB(sqldriver.OpenConnectorClient(qc, "app")))
```

`sqlite.WrapDB(db *sql.DB, opts ...liteorm.Option) *liteorm.DB` is the seam `Open` uses internally; unlike `Open`, it does not connect. `sqlite.SQLDB(sess) (*sql.DB, bool)` returns the underlying handle of a local or a remote session, and `false` for a transaction, a pinned connection or another backend; `sqlite.Native` reaches only a local one.

## What works over the wire

Anything not listed returns `sqlite.ErrUnsupportedBackend` on a remote session.

- **search** — only `search.For[T]` (`.Vector` / `.FullText` / `.Hybrid`), run as SQL against the `vec0`/`fts5` sidecars on the server (server must have `vec0` registered; `fts5` is built in). The low-level `NewVector`/`NewFullText`/`OpenVector`/`OpenFullText`/`NewSpellfix` are local-only.
- **changeset** — `Capture`/`Invert`/`Concat`, and `Apply` without options (SESSION extension, server-side). `Apply` with `WithConflictHandler`/`WithTableFilter` is an error remotely.
- **large objects** — transfer **whole**: `lob.WriteFrom` / `ReadAll` / `Size` / `Drop` only. A remote `WriteFrom` takes the field's `lob` tag defaults; a per-call option is an error. Streaming handles, `InTx`, `Stat`, `Clone`, `List`/`ListAfter`/`Objects`, `SetCompression` and versions are local-only.

## Pitfalls

- **Streaming LOB is local-only.** The streaming handle API (`lob.OpenWriter`/`Read`/`Truncate`, native `io.WriterAt`/`io.ReaderAt`) does not work remotely — over the wire, blobs move whole. Use a local DB (`Open`/`OpenEncrypted`/vault) for partial/streaming blob I/O.
- **Forgetting the blank import** means the `quicsql://` scheme isn't registered and `Open` fails.
- **A token needs TLS.** The driver fails closed — it refuses a credential over a plaintext/unverified transport (`h1`, `h2c`, `insecure=1`); use `transport=h2`/`h3` (a `transport=unix` socket is exempt; `allow_insecure_auth=1` overrides on a trusted local link).
- Vector search needs `vec0` registered on the **server**; you don't register it client-side.
- **No read-only transactions.** `BeginTx` with `liteorm.TxOptions{ReadOnly: true}` is an error on a remote session (the driver would begin a read-write one). Restrict writes with a read-only grant on the server.
- **No connection of the server to yourself outside a transaction**, not even in `RunPinned`. A lone `BEGIN`, `SAVEPOINT` or `PRAGMA foreign_keys=OFF` returns `liteorm.ErrUnsupported`: use `liteorm.Transaction`, and send a table rebuild with its pragmas as the text of one `ExecContext` or as one `StatementBegin` … `StatementEnd` block of a migration file. Other pragmas reach some connection of the server and stay there for other clients.
- **A statement whose context ends while it runs ends its transaction**, also a read. What follows matches `liteorm.ErrTransactionLost`; begin the work again. The server holds the locks until its `tx_idle_timeout`.
- **Times are stored in the local text form** (`2026-03-04 03:06:07.5 +0000 UTC`). Earlier versions left them to the driver, which writes RFC 3339 (`2026-03-04T03:06:07.5Z`): such rows read back right but compare and match wrongly in SQL. Stop the old programs, then convert each time column once with the statement in `docs/guides/quicsql.md` ("Times written in the old form"). For SQLite's date functions write `date(substr(at, 1, 19))`.
- **A string that isn't valid UTF-8 is refused** with `liteorm.ErrInvalidArgument`, since it would be changed on the way. Use a `[]byte` field.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/sqlite (`Open`, `WrapDB`, `SQLDB`). Guide: `docs/guides/quicsql.md`.
- Related: the using-liteorm, sqlite-search, large-objects, and changesets skills — within the remote scope above.
