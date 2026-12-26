# Postgres features

LiteORM's Postgres backend runs over the native pgx API (pgxpool, not the `database/sql` shim), so you get the binary protocol scan path and pgx's native fast paths. On top of the portable query and orm front-ends, a handful of Postgres-specific capabilities are available: `RETURNING`, `CopyFrom` bulk insert, `LISTEN`/`NOTIFY`, and JSONB / array operators.

Open a Postgres database with `liteorm.org/dialect/postgres`:

```go
import "liteorm.org/dialect/postgres"

db, err := postgres.Open(ctx, "postgres://user:pass@host:5432/dbname")
```

## RETURNING and bulk insert

Postgres has `RETURNING`, so an insert reads its generated key back in the same statement (Postgres has no last-insert id), and the update and delete builders' `Returning` hands back the changed rows. Bulk insert uses Postgres's `COPY` protocol: `query.Repo.InsertMany` on a `*liteorm.DB` streams the rows through pgx's `CopyFrom`, the fast path for loading many rows; inside a transaction it falls back to multi-row `INSERT … VALUES`. Both are reached through the portable front-ends; see [Writing with the query builder](query-writing.md) and the [backends reference](../reference/backends.md) for the capability matrix.

## LISTEN / NOTIFY

`postgres.Listen` subscribes to one or more channels on one connection of its own (LISTEN is connection-scoped, so it cannot ride the pool's round-robin). Pass the `*liteorm.DB` returned by `postgres.Open`; a transaction or a pinned handle is an error. `Receive` blocks until a notification arrives or the context is cancelled.

```go
l, err := postgres.Listen(ctx, db, "jobs")
if err != nil {
	return err
}
defer l.Close(ctx)

for {
	n, err := l.Receive(ctx) // postgres.Notification{Channel, Payload, PID}
	if err != nil {
		return err // wraps ctx.Err() on cancellation
	}
	fmt.Printf("on %s from pid %d: %s\n", n.Channel, n.PID, n.Payload)
}
```

Run one `Receive` loop per listener: `Add`, `Remove` and `Receive` are for one goroutine at a time, and a call made while another is running returns an error. `Close` may be called from any goroutine, so a shutdown handler can end a loop blocked in `Receive`, which then returns `postgres.ErrListenerClosed`; every call on a closed listener returns it. Subscribe to more channels with `l.Add(ctx, "other")`, drop one with `l.Remove(ctx, "jobs")`, and always `Close` it: `Close` closes the connection, and nothing else does.

The connection comes from the pool, with the `BeforeConnect`, `AfterConnect` and `BeforeClose` hooks of its configuration, but it leaves the pool for good. So a listener takes no place in the pool, even in one of a single connection, and each listener is one server connection above the pool's limit: count them in when you set the pool's size against the server's `max_connections`. `Listen` itself waits for a connection of the pool like any statement, until its context ends. `db.Close()` neither waits for a listener nor ends it: a listener goes on receiving until its own `Close`.

Send a notification with `postgres.Notify`, on the `*liteorm.DB` or on any session over it (inside a transaction, Postgres delivers it at commit):

```go
err := postgres.Notify(ctx, db, "jobs", "job-42 ready")
```

The channel name is passed as a bound parameter to `pg_notify`, so there is no identifier interpolation to get wrong.

## Closing the pool

`db.Close()` waits until every connection taken from the pool has been given back, with no timeout: that is how pgxpool closes. New statements fail as soon as `Close` is called; what already has a connection must end first:

- A statement that is still running. Cancelling its context stops it. A `CopyFrom` ends only when its rows do, so a source that blocks has to watch the context itself.
- An open transaction. It ends with the context it began with, unless that context can't end (`context.Background()`) or the transaction lent out its `*pgx.Conn`; then only `Commit` or `Rollback` ends it.
- Rows outside a transaction, until they are read to the end or closed. Cancelling their context isn't enough: it stops the query, but the connection goes back with `Close`.
- A `RunPinned` callback, until it returns.
- A connection you acquired from the pool of `postgres.Pool` yourself, until you release it.
- A hook of the pool's configuration (`BeforeClose`, `AfterRelease`) that blocks.

A listener isn't among them: it has [a connection of its own](#listen--notify). When the server doesn't answer any more, pgx gives up on each connection after a while, so `Close` can then take some seconds.

## JSONB and array operators

JSONB containment and the array operators live in the `liteorm.org/query` package and are gated to Postgres: building them against another dialect fails at build time rather than producing opaque SQL. JSON key extraction is gated the same way, to SQLite and Postgres. Path keys and values are always bound parameters — never interpolated.

### JSON path extraction and containment

`query.JSON` names a JSON/JSONB column. Drill into object keys with `Key`, then compare the extracted text or test containment. Path extraction (`->` / `->>`, `FeatJSONPath`) runs on SQLite and Postgres only, and is rejected at build time on MySQL and SQL Server; the `@>` containment operator (`ContainsJSON`) is Postgres-only. A key is the literal name of an object member on both, so `Key("a.b")` reads the member named `a.b`, not a path; chain `Key` to go deeper. A value `ContainsJSON` can't encode is a build error.

The column's field must be one that can hold JSON, or the query fails when it is built, naming the column. A field can when it declares the type (`orm:"data,type:jsonb"`), when its [codec](field-codecs.md) stores text (`codec:json`), when it is a `string` or `[]byte`, and when its type converts itself (`driver.Valuer`, `sql.Scanner`). For a column the model doesn't describe that way, or doesn't have, chain `Unvalidated`: `query.JSON("data").Unvalidated().Key("city")`.

```go
import "liteorm.org/query"

// data->>'city' = 'Paris'
query.JSON("data").Key("address").Key("city").Eq("Paris")

// other comparisons on the extracted text
query.JSON("data").Key("status").In("open", "pending")
query.JSON("data").Key("name").Like("Ada%")

// jsonb containment (Postgres only): data @> '{"active":true}'
query.JSON("data").ContainsJSON(map[string]any{"active": true})
```

The `jsonb` key-existence operators `?`, `?|` and `?&` have no typed form. In a raw fragment, where `?` is the marker of an argument, write the operator's `?` twice, as in `Where("data ?? ?", "k")`; see [question marks in a fragment](query-raw.md#question-marks-in-a-fragment).

### Array operators

`query.Array[E]` names a Postgres array column of element type `E`. All its operators are Postgres-only. A model field for such a column is a plain slice of the element type, such as `[]string`, which the driver binds and scans as an array; a `type:` tag (`orm:"tags,type:text[]"`) gives `AutoMigrate` the column type. A fixed-size array such as `[3]int64` works the same way for a column whose arrays all have that length. Postgres is the only backend that stores a slice or fixed-size array field without a [codec](field-codecs.md); on the others such a model is refused.

`E` must fit the elements of the field's slice as a column token's value type [fits its field](query-reading.md#the-value-type), so `query.Array[int64]` on a `[]string` field is a build error, and so is `query.Array` on a field that is no array, such as an `int64`. A `string` field holds the array as Postgres's text and fits any `E`. `Unvalidated` waives the check.

```go
// tags @> ARRAY['go','sql'] — column contains all of these
query.Array[string]("tags").ContainsAll("go", "sql")

// tags && ARRAY['go','rust'] — column shares at least one element
query.Array[string]("tags").Overlaps("go", "rust")

// 'go' = ANY(tags) — element membership
query.Array[string]("tags").Has("go")

// tags <@ ARRAY['go','sql','rust'] — every element is in this set
query.Array[string]("tags").ContainedBy("go", "sql", "rust")
```

Use these predicates anywhere a filter is accepted in the query front-end.

## Arrays, ranges, intervals and network addresses

A `string` or `*string` field holds a value of the built-in array, range, multirange, interval and network-address types as the text Postgres prints for it: `{a,"b c"}` for a `text[]`, `[1,10)` for an `int4range`, `1 day 02:00:00` for an `interval`, `10.0.0.1` for an `inet` and `10.0.0.0/8` for a `cidr`. Writing goes the same way: the string is Postgres's input syntax for the type, in inserts, updates and filters. [`gen.FromDB`](codegen.md) generates such fields.

```go
type Booking struct {
	ID     int64
	Tags   string  // text[]: `{a,"b c"}`
	Seats  string  // int4range: "[1,10)"
	Length *string // interval, nullable: "1 day 02:00:00"
}
```

`Row.Scan` also reads these columns into Go values: `[]string`, `[]int64`, `[]time.Time` and the like for an array, `time.Duration` for an interval without days or months, the [types below](#network-address-fields) for an address, and the `pgtype` types of pgx (`pgtype.Interval`, `pgtype.Range[pgtype.Int4]`).

```go
var tags []string
err := db.QueryRowContext(ctx, "SELECT tags FROM bookings WHERE id = $1", id).Scan(&tags)
```

These columns come back in the text format, which follows the session's settings. Keep `IntervalStyle` at `postgres` to scan an interval into anything but a string, and `DateStyle` at an `ISO` style to do so with an array or range of dates or timestamps; both are the server's defaults.

### Network-address fields

The driver stores three struct types of the standard library by itself, so on Postgres a model field of one, a pointer to one or a slice of them needs no [codec](field-codecs.md), and `AutoMigrate` gives it a column type without a `type:` tag:

| Go type | Column type | `NULL` |
| --- | --- | --- |
| `netip.Addr` | `INET` | the zero `Addr`, which is not a valid address |
| `netip.Prefix` | `CIDR` | the zero `Prefix`, which is not a valid prefix |
| `net.IPNet` | `CIDR` | none: a `NULL` is an error, and the zero `IPNet` can't be written; use `*net.IPNet` |
| a slice of one of them | an array, such as `INET[]` | nil |

```go
type Host struct {
	Addr   netip.Addr   `orm:"addr,pk"` // inet
	Subnet netip.Prefix                 // cidr
	Peers  []netip.Addr                 // inet[]
}

query.Select[Host](db).Filter(query.Col[netip.Prefix]("subnet").Eq(netip.MustParsePrefix("10.0.0.0/24")))
```

A `CIDR` column refuses a prefix with bits set to the right of its mask, such as `10.0.0.7/24`; declare `type:inet` for a field that holds one, or call `Masked` on the prefix. The other backends have no such columns, so there a model with one of these fields and no codec is an error naming the field, before any SQL runs; with `codec:json` it works on every backend.

`net.IP` and `net.HardwareAddr` are byte slices and `time.Duration` is an integer, so they have a column on every backend: `BYTEA` and `BIGINT` on Postgres. A `type:` tag puts them in the Postgres type instead: `orm:"ip,type:inet"`, `orm:"mac,type:macaddr"`, `orm:"length,type:interval"`. Either way a `NULL` reads into `net.IP` and `net.HardwareAddr` as the nil slice, as on every backend.

A `BYTEA` column also reads into a `string` or `*string`, which gets the bytes as they are, as from the binary types of the other backends.

## See also

- [Backends reference](../reference/backends.md) — capability matrix and DSN shapes.
- [Dialects reference](../reference/dialects.md) — placeholder style, quoting, and feature flags.
- [Errors](errors.md) — Postgres SQLSTATEs normalized to portable sentinels, and `ErrExclusion` for an [exclusion constraint](errors.md#exclusion-constraints).
- Full API: [`liteorm.org/dialect/postgres`](https://pkg.go.dev/liteorm.org/dialect/postgres) and [`liteorm.org/query`](https://pkg.go.dev/liteorm.org/query).
