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

`postgres.Listen` subscribes to one or more channels on one connection of its own (LISTEN is connection-scoped, so it cannot ride the pool's round-robin). Pass the `*liteorm.DB` returned by `postgres.Open`; a transaction or a pinned handle is an error, and so is a PgBouncer that shares its connections, where it can be told ([behind a pooler](#behind-a-connection-pooler)). `Receive` blocks until a notification arrives or the context is canceled.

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

- A statement that is still running. Canceling its context stops it. A `CopyFrom` ends only when its rows do, so a source that blocks has to watch the context itself.
- An open transaction. It ends with the context it began with, unless that context can't end (`context.Background()`) or the transaction lent out its `*pgx.Conn`; then only `Commit` or `Rollback` ends it.
- Rows outside a transaction, until they are read to the end or closed. Canceling their context isn't enough: it stops the query, but the connection goes back with `Close`.
- A `RunPinned` callback, until it returns.
- A connection you acquired from the pool of `postgres.Pool` yourself, until you release it.
- A hook of the pool's configuration (`BeforeClose`, `AfterRelease`) that blocks.

A listener isn't among them: it has [a connection of its own](#listen--notify). When the server doesn't answer anymore, pgx gives up on each connection after a while, so `Close` can then take some seconds.

## Behind a connection pooler

A pooler such as PgBouncer sits between your program and the server and gives a connection of the server to several clients in turn. How it does that decides what works:

- **By the session** (`pool_mode = session`): a client keeps its connection of the server for as long as it is connected. Everything works as over a direct connection.
- **By the transaction** (`pool_mode = transaction`): a client has a connection of the server for one transaction, or for one statement outside of a transaction. The rest of this section is about this mode. Pooling by the statement allows no transactions, and isn't enough for LiteORM.

### The query mode

pgx prepares each statement under a name, and the pooler has to know about those names:

| PgBouncer | `default_query_exec_mode` |
| --- | --- |
| 1.21 or later with `max_prepared_statements` above 0, which is the default from 1.24 on | leave it out |
| older, or with `max_prepared_statements = 0` | `cache_describe` |

With the wrong one, statements fail with `prepared statement "stmtcache_…" already exists` (`42P05`) or `does not exist` (`26000`). `cache_describe` has no named statements, needs no more round trips than the default, and sends values the same way. `exec` and `simple_protocol` work behind a pooler too, but nothing there calls for them; see [pgx's query modes](connecting.md#pgxs-query-modes).

### What works, and what doesn't

Queries, transactions with their savepoints and row locks, `InsertMany` with its `COPY`, `Notify`, `AutoMigrate` and migrations work as they do over a direct connection, also when several instances migrate at once. A transaction that is cut short, because its context ended or the program died, is rolled back, and the next client never finds it open.

What belongs to a *session* of the server doesn't work, and mostly nothing says so. `RunPinned` keeps one connection to the pooler, not one to the server, so two statements in it may run on two connections of the server:

| | Behind the pooler |
| --- | --- |
| `SET`, in `RunPinned`, in an `AfterConnect` hook or in a migration without a transaction | **no error:** counts for some of your statements, and for those of other clients until the pooler closes that connection |
| temporary tables | `relation … does not exist`, now and then |
| `pg_advisory_lock` | **no error:** the unlock may miss, and the lock stays with the pooler |
| `postgres.Listen` | an error when PgBouncer names its `pool_mode` at the login (1.26 or later), else **no error** and no notifications |
| settings in the DSN, such as `statement_timeout` | PgBouncer refuses the login, `unsupported startup parameter`, unless it is told to ignore them |
| `timezone` and `application_name` in the DSN | work |
| `search_path` in the DSN | refused by some versions of PgBouncer; **others accept it, and statements can still run with the path of another client** |

Do this instead:

- Set what should always count on the server, for the role or the database: `ALTER ROLE app SET search_path = app` or `ALTER DATABASE app SET statement_timeout = '5s'`. New connections of the server get it.
- Set what one piece of work needs inside a transaction, with `SET LOCAL`. The same goes for temporary tables (`ON COMMIT DROP`) and advisory locks (`pg_advisory_xact_lock`).
- Open a second `*liteorm.DB` over a direct connection for a `Listener`, and for migrations that need a setting outside a transaction.

A `NoTx` migration in Go needs two connections, of your pool and of the pooler's: a transaction on the second one holds the lock that makes other instances wait.

A login that PgBouncer refuses is `liteorm.ErrAuthentication`, as one that the server refuses. Two messages of PgBouncer can surprise. `prepared statement name is already in use` closes a connection on which a statement that can't be prepared, such as one with a wrong column name, is tried again; correct the statement. And a statement of a program that has died goes on to its end on the server, with its locks, before its transaction is rolled back; `statement_timeout` limits that.

### After a change to a table

A server connection keeps the statements that were prepared on it, and what they return. When a column that a statement returns gets another type, or a `SELECT *` more or fewer columns, the statement fails with `cached plan must not change result type` (`0A000`). Statements that LiteORM builds name their columns, so a new column in the table doesn't concern them.

- Over a direct connection each statement fails once on each connection that has it prepared, and works from then on.
- Behind PgBouncer it goes on failing until the pooler replaces its connections to the server, after `server_lifetime`, an hour by default. Run `RECONNECT` on PgBouncer's admin console after such a migration. In the query mode `cache_describe` the error doesn't come up, for the price that the server plans every statement anew.

**The types of the arguments are kept as well, without an error.** After `ALTER COLUMN … TYPE`, a program that is still running sends values as the old type: into a column that was an `INTEGER` and is now `NUMERIC` it writes 2 for 2.1, and into one that was a `TIMESTAMP` and is now a `TIMESTAMPTZ`, a time in the zone of the session. So stop the programs that write the column before you change its type, run `RECONNECT` if there is a PgBouncer, and start them again. Where they can't stop, add a new column instead and [move over to it](deploying-migrations.md#online-vs-offline-changes).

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

A `JSON`, `JSONB` or `XML` value goes into a field of a string or `[]byte` type, one of your own included, as its text: `"active"` keeps its quotes, and a JSON `null` is the text `null`, not a nil pointer. A type with an `UnmarshalJSON` method, a struct, a map or a number is decoded.

The `jsonb` key-existence operators `?`, `?|` and `?&` have no typed form. In a raw fragment, where `?` is the marker of an argument, write the operator's `?` twice, as in `Where("data ?? ?", "k")`; see [question marks in a fragment](query-raw.md#question-marks-in-a-fragment).

### Array operators

`query.Array[E]` names a Postgres array column of element type `E`. All its operators are Postgres-only. A model field for such a column is a plain slice of the element type, such as `[]string`, which the driver binds and scans as an array, and `AutoMigrate` gives it an array column of the elements' type, `TEXT[]` here. A `type:` tag (`orm:"tags,type:varchar(20)[]"`) names another type. A fixed-size array such as `[3]int64` works the same way for a column whose arrays all have that length. Postgres is the only backend that stores a slice or fixed-size array field without a [codec](field-codecs.md); on the others such a model is refused.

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

A `string` or `*string` field holds a value of the built-in array, range, multirange, interval and network-address types as the text Postgres prints for it: `{a,"b c"}` for a `text[]`, `[1,10)` for an `int4range`, `1 day 02:00:00` for an `interval`, `10.0.0.1` for an `inet` and `10.0.0.0/8` for a `cidr`. Writing goes the same way: the string is Postgres's input syntax for the type, in inserts, updates and filters. [`gen.FromDB`](codegen.md) generates such fields, with the column's type in the tag (`type:text[]`).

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
err := db.QueryRow(ctx, "SELECT tags FROM bookings WHERE id = $1", id).Scan(&tags)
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
