---
name: postgres-advanced
description: Use when working with Postgres-specific liteorm features — LISTEN/NOTIFY, or typed JSONB and array column operators.
---

# Postgres advanced

Import `liteorm.org/dialect/postgres`. These features require a session opened by `postgres.Open(ctx, dsn)`. The JSONB/array operators are gated by dialect features, so building them against another backend fails loudly at build time.

## LISTEN / NOTIFY

`Notify` sends on any pooled connection; `Listen` acquires one dedicated connection (LISTEN is connection-scoped) and `Receive` blocks for messages.

```go
// Publish
_ = postgres.Notify(ctx, db, "jobs", "payload-string")   // channel + payload bound, not interpolated

// Subscribe
l, err := postgres.Listen(ctx, db, "jobs")               // *Listener; sess must be a *liteorm.DB
defer l.Close(ctx)                                        // UNLISTEN + return conn to pool
for {
    n, err := l.Receive(ctx)                              // blocks; err == ctx.Err() on cancel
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

Path extraction (`Eq`/`Ne`/`Like`/`In`) works on SQLite too; `ContainsJSON` (`@>`) is Postgres-only. The key-existence operators `?`, `?|`, `?&` can't be written in a raw fragment (`?` is the placeholder): use `Where("jsonb_exists(data, ?)", "k")`, `jsonb_exists_any`, `jsonb_exists_all`.

## Array operators

`query.Array[E]("col")` for a Postgres array column — all operators are Postgres-only.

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

## Pitfalls

- `Listen` needs a `*liteorm.DB` opened by `dialect/postgres` — it returns an error otherwise.
- Always `Close` a `Listener`: it runs `UNLISTEN *`, discards buffered notifications and returns the dedicated connection to the pool (or drops the connection if UNLISTEN fails).
- `db.Close()` waits, without a timeout, for every connection taken from the pool: end open transactions, rows, pinned callbacks and Listeners first.
- JSONB `Contains` and all array operators are Postgres-only; the query builder rejects them at BUILD time on other dialects (a clear error, not bad SQL). Plain JSON path extraction is the exception and works on SQLite.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/postgres and https://pkg.go.dev/liteorm.org/query
