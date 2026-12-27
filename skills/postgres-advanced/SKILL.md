---
name: postgres-advanced
description: Use when working with Postgres-specific liteorm features — LISTEN/NOTIFY, typed JSONB and array column operators, fields for array, range, interval and inet columns, or running behind PgBouncer.
---

# Postgres advanced

Import `liteorm.org/dialect/postgres`. These features require a session opened by `postgres.Open(ctx, dsn)`. The JSONB/array operators are gated by dialect features, so building them against another backend fails loudly at build time.

## LISTEN / NOTIFY

`Notify` sends on any pooled connection; `Listen` takes one connection out of the pool for good (LISTEN is connection-scoped) and `Receive` blocks for messages.

```go
// Publish
_ = postgres.Notify(ctx, db, "jobs", "payload-string")   // channel + payload bound, not interpolated

// Subscribe
l, err := postgres.Listen(ctx, db, "jobs")               // *Listener; sess must be a *liteorm.DB
defer l.Close(ctx)                                        // closes its connection
for {
    n, err := l.Receive(ctx)                              // blocks; on cancel err wraps ctx.Err() (use errors.Is)
    if err != nil { return err }
    use(n.Channel, n.Payload, n.PID)                      // postgres.Notification{Channel, Payload string; PID uint32}
}
```

`l.Add(ctx, "more")` / `l.Remove(ctx, "ch")` adjust subscriptions on the same connection. Run one `Receive` loop per listener: a second concurrent `Add`/`Remove`/`Receive` returns an error. `Close` is safe from any goroutine; it ends a blocked `Receive`, and every later call returns `postgres.ErrListenerClosed`.

## JSONB operators

`query.JSON("col")` drills into object keys, then compares the extracted text or tests containment. Keys and values are always bound parameters, and a key is a literal member name (`Key("a.b")` is not a path). Key extraction (`->`/`->>`, `FeatJSONPath`) also runs on SQLite; MySQL and SQL Server reject it at build time. `ContainsJSON` (`@>`) is Postgres-only.

```go
import "liteorm.org/query"

query.JSON("data").Key("city").Eq("Paris")                      // ->> path, text compare
query.JSON("data").Key("address").Key("city").Eq("Paris")       // nested: chain Key
query.JSON("data").Key("role").In("admin", "owner")             // Eq Ne Like In
query.JSON("data").ContainsJSON(map[string]any{"active": true}) // jsonb @> (value JSON-encoded)
```

Path extraction (`Eq`/`Ne`/`Like`/`In`) works on SQLite too; `ContainsJSON` (`@>`) is Postgres-only. For the key-existence operators `?`, `?|`, `?&` write the operator's `?` twice in a raw fragment: `Where("data ?? ?", "k")`, `Where("data ??| ?", []string{"a", "b"})`.

The field must be able to hold JSON (`type:jsonb`, `codec:json`, a `string`, `[]byte`, or a `Scanner`/`Valuer`), else the query is a build error; `query.JSON("data").Unvalidated()` waives it. A string or `[]byte` type, named or not, reads the JSON text as it is (`"active"` with its quotes, JSON null as `null`).

## Array operators

`query.Array[E]("col")` for a Postgres array column — all operators are Postgres-only. `E` must fit the elements of the field's slice (a `string` field, the array as text, fits any `E`); a mismatch is a build error unless `.Unvalidated()`.

```go
query.Array[string]("tags").ContainsAll("go", "db") // col @> ARRAY[...]   (has all)
query.Array[string]("tags").ContainedBy("go", "db") // col <@ ARRAY[...]
query.Array[string]("tags").Overlaps("go", "db")    // col && ARRAY[...]   (shares any)
query.Array[string]("tags").Has("go")               // 'go' = ANY(col)     (membership)
```

Use them in a normal `Filter`:

```go
query.Select[Doc](db).Filter(query.Array[string]("tags").Has("go")).All(ctx)
```

## Array, range, interval and network-address fields

A `string`/`*string` field reads and writes these built-in types as Postgres's text: `{a,"b c"}` (`text[]`), `[1,10)` (`int4range`), `1 day 02:00:00` (`interval`), `10.0.0.1` (`inet`, a full-length mask is left out), `10.0.0.0/8` (`cidr`). `Row.Scan` also reads the same columns into `[]string`/`[]int64`/`[]time.Time`, `time.Duration` (no days or months), `netip.Addr`/`netip.Prefix`/`net.IPNet` and pgx's `pgtype` types. A `bytea` column reads into a `string`/`*string` as its raw bytes. Keep `IntervalStyle` and `DateStyle` at the server defaults (`postgres`, `ISO`) for non-string destinations.

Model fields may be `netip.Addr` (AutoMigrate: `INET`), `netip.Prefix` and `net.IPNet` (`CIDR`; it refuses host bits, so tag `type:inet` for `10.0.0.7/24`), pointers to them, or slices of them (`INET[]`), with no codec or `type:`. The zero `Addr`/`Prefix` is NULL; use `*net.IPNet` for a nullable one. `net.IP`/`net.HardwareAddr` are `BYTEA` and `time.Duration` `BIGINT` unless tagged `type:inet`/`macaddr`/`interval`. Other backends refuse the three struct types without a codec.

Slice fields get an array column of their elements' type from `AutoMigrate` (`[]string` → `TEXT[]`, `[16]byte` → `UUID`); `type:` names another.

Geometric and `tsvector` columns do not scan into a string: use `pgtype.Point`, `pgtype.TSVector` …, or select `col::text`. `bit`/`varbit` columns do, as `0101`.

## Pitfalls

- **An overlap is `liteorm.ErrExclusion` (`liteorm.IsExclusionViolation(err)`), not `ErrUnique`.** So a write reports that breaks an `EXCLUDE` constraint, or a key `WITHOUT OVERLAPS`. Declare either in a migration; `liteorm.ViolationOf(err)` has its name.
- A float for an integer column or parameter must be a whole number: `Where("n = ?", 2.5)` is `liteorm.ErrInvalidArgument`, not a match for 2. Round in Go, or cast the column (`n::float8 = ?`). A `[]byte` for a `UUID` must be its 16 bytes or its text.
- pgx's text modes (`default_query_exec_mode=exec` or `simple_protocol` in the DSN) store and compare values like the default mode: a statement with a `[]byte`, a time, a slice or another argument that isn't a string, number or bool asks the server for its types, once per connection. Still different there: a number for a text column is stored as its digits, and a bool for a JSON column is an error (`json.RawMessage("true")`). On your own `postgres.Pool` a `[]byte` goes as `bytea`.
- Behind PgBouncer with `pool_mode = transaction`: keep pgx's default mode when `max_prepared_statements` is above 0 (PgBouncer 1.21+, on by default from 1.24), else put `default_query_exec_mode=cache_describe` in the DSN. Session state is unsafe there, mostly without an error, also in `RunPinned` and an `AfterConnect` hook: use `SET LOCAL`, `pg_advisory_xact_lock` and `ON COMMIT DROP` in a transaction, and `ALTER ROLE … SET` for `search_path` or `statement_timeout`, not the DSN. `Listen` needs a direct connection. A `NoTx` Go migration needs a pool of two.
- Stop the programs that write a column before `ALTER COLUMN … TYPE`, and run `RECONNECT` on PgBouncer before they start again: prepared statements keep sending the old type, without an error.
- `Listen` needs a `*liteorm.DB` opened by `dialect/postgres` — it returns an error otherwise.
- Always `Close` a `Listener`: only that closes its connection. The pool keeps its size, so a pool of one connection works beside a listener, and each listener is one server connection above the pool's limit (mind `max_connections`).
- `db.Close()` waits, without a timeout, for every connection taken from the pool: close rows and end pinned callbacks and transactions first (a transaction also ends with the context it began with; rows need their `Close`). It doesn't wait for a `Listener`, which goes on receiving until its own `Close`.
- JSONB `Contains` and all array operators are Postgres-only; the query builder rejects them at BUILD time on other dialects (a clear error, not bad SQL). Plain JSON path extraction is the exception and works on SQLite.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/postgres and https://pkg.go.dev/liteorm.org/query
