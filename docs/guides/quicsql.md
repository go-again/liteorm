# Remote SQLite with quicSQL

LiteORM's SQLite backend runs a database in-process — pure Go, no C toolchain, via the sibling [gosqlite.org](https://pkg.go.dev/gosqlite.org). The same backend can also talk to a **remote SQLite server**, [quicSQL](https://quicsql.net), over the network: the same models, the same `query` and `orm` API, the same normalized errors. Only the DSN changes.

## Connecting

`sqlite.Open` dispatches on the DSN's shape. A bare path (`app.db`, `:memory:`) or a `file:` URI opens in-process; a DSN that starts with a URL scheme other than `file` opens a remote quicSQL server, and a scheme no driver registered is an error from `Open`. Blank-import the driver once so the `quicsql://` scheme is registered:

```go
import (
	_ "quicsql.net/client/sqldriver" // registers the quicsql:// scheme
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

db, err := sqlite.Open(ctx, "quicsql://host:7777/app?transport=h2&token=…")
if err != nil {
	return err
}
defer db.Close()

// From here it's the ordinary SQLite backend — remote is invisible to your code.
_ = orm.AutoMigrateAll(ctx, db, []any{User{}, Post{}})
```

`Open` runs a first statement on the server before it returns, so an unreachable server or a rejected credential is an error from `Open`, not from the first query.

`orm.AutoMigrateAll`, the `orm.Repo`, the `query` builder, transactions (with `SAVEPOINT`-nested `Begin`), schema introspection, and migrations all run as SQL on the server, and SQLite constraint violations normalize to the same `liteorm.ErrUnique` / `ErrForeignKey` / … sentinels you get locally.

**No read-only transactions.** The quicSQL driver begins every transaction read-write, so `BeginTx` with `liteorm.TxOptions{ReadOnly: true}` returns an error on a remote session instead of beginning a transaction that would accept writes. To keep a client from writing, give it a read-only grant on the server.

**Settings of a connection.** Outside a transaction the server runs each statement on any of its own connections, also on a handle that `RunPinned` or `WrapConn` pinned: what is pinned is a connection of the driver, not one of the server. A `PRAGMA` that sets something for its connection may therefore miss the statements after it, and it stays for whichever client the server gives that connection next. LiteORM refuses the two dangerous cases with `liteorm.ErrUnsupported`. One is a statement that only begins a transaction, `BEGIN` or `SAVEPOINT`: the transaction would stay open on that connection of the server, and what other clients write there next would be lost with it. Use `Begin` or `liteorm.Transaction`. The other is a statement that only turns `PRAGMA foreign_keys` off, because the table rebuild that usually follows would delete the rows that reference the table. Send such a rebuild as the text of one `ExecContext`, which the server runs on one connection. In a migration file that is a block; a step without it is refused before any step runs, so the ledger stays clean. A [migration in Go](migrations.md#what-a-go-migration-runs-in) can't be checked beforehand and is unfinished after such an error. The block:

```sql
-- liteorm:no-transaction
-- +goose StatementBegin
PRAGMA foreign_keys=OFF;
CREATE TABLE parent_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT);
INSERT INTO parent_new (id, name) SELECT id, name FROM parent;
DROP TABLE parent;
ALTER TABLE parent_new RENAME TO parent;
PRAGMA foreign_keys=ON;
-- +goose StatementEnd
```

When a statement of the block fails, the ones after it don't run, so foreign keys stay off on that connection of the server until it is restarted. Try such a migration on a copy first.

**A statement that is cut short ends its transaction.** When the context of a statement in a remote transaction ends while the server runs it, or its answer is lost on the way, the transaction can't go on, also after a read. Every later statement on it and its `Commit` return an error that matches `liteorm.ErrTransactionLost` and wraps the one that led to it, and nothing of the transaction is stored. The server learns of it only when the transaction has been idle for its `tx_idle_timeout`; until then it holds the locks the transaction took, and other writers get `liteorm.ErrLockTimeout`. Give a transaction that has written a context that leaves it time to finish, and set a short `tx_idle_timeout` on the server.

**Other differences from a local database.**

- A transaction begins without the write lock, where a local one takes it at once. One that reads and then writes fails with `liteorm.ErrSerialization`, without waiting, when another client has written in between. Run it with `liteorm.TransactionRetry`.
- A time is stored as the text a local database gets, `2026-03-04 03:06:07.5 +0000 UTC`, so order, comparisons and equality are right, also in a file that is used both locally and through a server. A file that local connections open with a `_time_format`, `_timezone` or `_time_integer_format` parameter holds another form, so don't use such a file through a server. Earlier versions of LiteORM, and other programs that give the quicSQL driver a `time.Time`, write another form: see [times written in the old form](#times-written-in-the-old-form). SQLite's own date functions don't read LiteORM's form: write `date(substr(at, 1, 19))`.
- Text that isn't valid UTF-8 would be changed on the way, each wrong byte into the replacement character `U+FFFD`. A string argument with such text is refused with `liteorm.ErrInvalidArgument`: store it in a `[]byte` field. Text that is in the database already, written locally or by another program, is changed when it is read; `CAST(name AS BLOB)` reads its bytes.
- Older versions of LiteORM stored a nil `[]byte` as an empty value and not as NULL. `UPDATE t SET c = NULL WHERE typeof(c) = 'blob' AND length(c) = 0` corrects the rows. **Nothing tells such a value from an empty one your program stored on purpose**, so run it only on a column where empty has no meaning of its own.
- The driver has no named parameters: an argument given as `sql.Named` is an error.
- The server cuts a result at 100,000 rows by default, and reading it to the end returns an error. It refuses a request of more than 8 MiB. Both are settings of the server.
- `RowsAffected` is 0 for a statement with `RETURNING` or one that begins with `WITH`, run through `ExecContext`.

**Credentials require TLS.** A `token` (or any credential) rides in the DSN, so use a verified TLS transport — `transport=h2` or `h3`. The driver **fails closed**: it refuses to connect when a credential would ride an unverified or plaintext channel (`insecure=1`, `transport=h2c`, or the `h1` default) rather than send the token in the clear. A `transport=unix` socket is local and exempt. On a trusted local link, `allow_insecure_auth=1` lifts the refusal explicitly.

## Times written in the old form

The quicSQL driver writes a `time.Time` as RFC 3339 text, `2026-03-04T03:06:07.5Z`, and LiteORM used to leave it to that. Such text doesn't sort within a second, and SQLite compares it wrongly with the form LiteORM writes now: a filter on an instant doesn't find an old row, and a range over one day misses some. LiteORM still reads old rows as the right instant. If programs have written times to a database through quicSQL, convert it once:

1. Stop the programs that write the old form, or update them: earlier builds of yours, and any that use the quicSQL driver without LiteORM. A row they write later is in the old form again.
2. Run the statement below for every column that holds a `time.Time`, with your names for `events` and `at`. That includes `created_at`, `updated_at`, `deleted_at` and every nullable time. Leave out columns that hold text of your own, such as a JSON document or a date your program formats itself: the statement would change text that happens to be an RFC 3339 time. Fields with a `tz:` option and codecs such as `unixtime` never had the old form.
3. Start the new programs.

```sql
UPDATE events
SET at = coalesce((
  SELECT rfc_utc || rtrim(rtrim(rfc_fraction, '0'), '.') || ' +0000 UTC'
  FROM (
    SELECT rfc_fraction, datetime(rfc_clock, CASE rfc_zone WHEN 'Z' THEN 0 ELSE
        (CASE substr(rfc_zone, 1, 1) WHEN '+' THEN -1 ELSE 1 END) * (substr(rfc_zone, 2, 2) * 60 + substr(rfc_zone, 5, 2))
      END || ' minutes') AS rfc_utc
    FROM (
      SELECT rfc_clock, rfc_zone, substr(at, 20, length(at) - 19 - length(rfc_zone)) AS rfc_fraction
      FROM (
        SELECT substr(at, 1, 19) AS rfc_clock,
          CASE substr(at, 20, 1) WHEN '.' THEN ltrim(substr(at, 21), '0123456789') ELSE substr(at, 20) END AS rfc_zone
      )
    )
    WHERE (rfc_zone = 'Z' OR rfc_zone GLOB '[+-][0-2][0-9]:[0-5][0-9]' AND substr(rfc_zone, 2, 2) < '24')
      AND length(rfc_fraction) BETWEEN 0 AND 10 AND rfc_fraction <> '.'
      AND datetime(rfc_clock, '0 days') = replace(rfc_clock, 'T', ' ')
      AND length(CAST(at AS BLOB)) = length(at)
  )
  WHERE rfc_utc >= '0'
), at)
WHERE typeof(at) = 'text'
  AND at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]*';
```

It turns every RFC 3339 time with up to nine digits of fraction, with `Z` or an offset, into the form LiteORM writes, in UTC and without losing a digit. NULL, rows that have the new form already, and other text keep their value, so it is safe to run twice. A time that falls outside the years 0 to 9999 in UTC keeps its value too, since LiteORM can't store it.

- Run it on a copy first, or make a backup.
- A unique column can hold the same instant in both forms. The statement then fails with a constraint error and changes nothing: decide which row to keep, and run it again. When foreign keys refer to the column, convert both sides in one transaction that begins with `PRAGMA defer_foreign_keys=ON`.
- It rewrites the entries of every index on the column, and it fires the table's `UPDATE` triggers.
- The server interrupts a statement after its `limits.statement_timeout`, 30 seconds by default, and nothing is changed then. Do a large table in parts, with `AND rowid BETWEEN 1 AND 100000` and so on at the end.

## mTLS and keyring auth: WrapDB

A DSN can't carry an mTLS client certificate or an ed25519 keyring. For those, build the `*sql.DB` yourself with the quicSQL client and adapt it with `sqlite.WrapDB` — the same seam `Open` uses internally:

```go
// qc is a *client.Client from quicsql.net/client, configured with your mTLS
// certificate or keyring; sqldriver turns it into a database/sql connector for
// the named database on the server.
db := sqlite.WrapDB(sql.OpenDB(sqldriver.OpenConnectorClient(qc, "app")))
```

`Open` with a `quicsql://` DSN is `WrapDB` over `sql.Open(gosqlite.DriverName, dsn)` plus the first statement that checks the server answers, so reach for `WrapDB` only when you built the connection yourself. `WrapDB` does not connect: the first statement you run reaches the server. `sqlite.SQLDB(sess)` returns the underlying `*sql.DB` if you need the driver handle directly.

`sqlite.WrapConn` adapts one `*sql.Conn` you took from that `*sql.DB`. The connection stays yours, and its `Close` waits for work still open on it, with no timeout: end every transaction and close all rows on the wrapped handle first. `RunPinned` on that handle does it for you, for the work of one function:

```go
sc, err := sqlDB.Conn(ctx)
if err != nil {
	return err
}
defer sc.Close()
// Closes rows and rolls back a transaction the function left open, and
// returns an error for the transaction.
return sqlite.WrapConn(sc).RunPinned(ctx, func(db *liteorm.DB) error {
	return work(ctx, db)
})
```

## Remote feature scope

This is the one statement of what the SQLite subpackages do over a remote handle; the other guides link here. Everything not listed as remote returns `sqlite.ErrUnsupportedBackend` on a remote session.

| Package | Works remotely | Local only |
| --- | --- | --- |
| [Search](sqlite-search.md) | `search.For[T]` — `.Vector`, `.FullText`, `.Hybrid` — and `search.Rebuild[T]` run as SQL against the `vec0`/`fts5` sidecars on the server, which must have `vec0` registered (`fts5` is built in). `AutoMigrate` provisions declared indexes there as usual. | The low-level handles: `NewVector`, `NewFullText`, `OpenVector`, `OpenFullText` (and so `search.Hybrid` over them), and `NewSpellfix` / `OpenSpellfix`. |
| [Large objects](large-objects.md) | Whole-object transfer: `lob.WriteFrom`, `ReadAll`, `Size`, `Drop`. A remote `WriteFrom` takes the options the field's `lob` tag provisioned; passing a per-call option is an error. | The streaming handles (`OpenWriter`, `Read`, `Truncate`, which return `io.WriterAt` / `io.ReaderAt`), `InTx` and the `*Tx` calls, `Stat`, `Clone`, `List` / `ListAfter` / `Objects`, `SetCompression`, and the version calls. |
| [Changesets](sqlite-changeset.md) | `changeset.Capture`, `Invert`, `Concat`, and `Apply` without options, all run by the SESSION extension on the server. | `Apply` with `WithConflictHandler` or `WithTableFilter`: both would run client-side against a server connection, so a remote `Apply` with options is an error. |

Use a local database (`Open` / `OpenEncrypted` / a [vault](vault.md)) when you need streaming or partial blob I/O, the low-level search handles, or a conflict handler.

## Where quicSQL fits

Together with the in-process backend, LiteORM's SQLite dialect spans both ends: an embedded, CGo-free database for a single process, and a shared, networked server for many — reached through one API. Postgres, MySQL, and SQL Server remain first-class for when you want those engines.

## See also

- [Connecting to a database](connecting.md) — opening every backend.
- [Backends](../reference/backends.md) — the per-dialect capability matrix.
- API: [`liteorm.org/dialect/sqlite`](https://pkg.go.dev/liteorm.org/dialect/sqlite) — `Open`, `WrapDB`, `SQLDB`.
