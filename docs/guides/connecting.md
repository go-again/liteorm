# Connecting to a database

Every LiteORM program starts by opening a database. Each backend lives in its own `liteorm.org/dialect/...` package and exposes an `Open` that returns a `*liteorm.DB` — the [session](context-session.md) that both the [query](query.md) and [orm](orm.md) front-ends accept. This page covers how to open each backend, the DSN shapes, in-memory SQLite, and passing options at open time; for the option catalog see [Configuration](../reference/configuration.md), and for the per-backend capability matrix see [Backends](../reference/backends.md).

## The shape of Open

Every backend returns the same `*liteorm.DB`, so the rest of your code is identical no matter which one you opened. Every `Open` takes a `context.Context` first; SQLite then takes a filesystem path or a `file:` URI, and the network backends a DSN string:

```go
var db *liteorm.DB
var err error

// one of:
db, err = sqlite.Open(ctx, "app.db")                     // path (or ":memory:")
db, err = postgres.Open(ctx, "postgres://…")             // DSN
db, err = mysql.Open(ctx, "user:pass@tcp(host:3306)/db") // DSN
db, err = mssql.Open(ctx, "sqlserver://…")               // DSN
```

Each backend also opens from its driver's own configuration, for what a string can't carry (see [opening from a driver configuration](#opening-from-a-driver-configuration)):

| Backend | From a string | From a driver configuration |
| --- | --- | --- |
| SQLite | `sqlite.Open(ctx, path)` | `sqlite.OpenConfig(ctx, gosqlite.Config{…})` |
| Postgres | `postgres.Open(ctx, dsn)` | `postgres.OpenConfig(ctx, *pgxpool.Config)` |
| MySQL, MariaDB | `mysql.Open(ctx, dsn)` | `mysql.OpenConfig(ctx, *mysql.Config)` |
| SQL Server | `mssql.Open(ctx, dsn)` | `mssql.OpenConfig(ctx, mssql.Config{…})`, `mssql.OpenConnector(ctx, driver.Connector)` |

Always `defer db.Close()` once you have a handle, and check the error. One handle serves the whole program: share it between goroutines rather than opening one for each (see [sharing handles between goroutines](context-session.md#sharing-handles-between-goroutines)). Every backend connects before `Open` returns: Postgres, MySQL and SQL Server ping the server, a local SQLite open applies its pragmas on a first connection, and a remote [quicSQL](#remote-quicsql) DSN runs a first statement on the server. So a bad DSN, wrong credentials, an unreachable server or an unopenable file is an error from `Open`, not from the first query. The `ctx` passed to `Open` bounds that step: a context that is already done fails `Open` before anything is opened or created, and one that ends while `Open` connects stops it where the driver can stop: for a local SQLite database the file open and its pragmas run to completion, and the check statement after them is interrupted; a vault container's load and a vault snapshot's inflation stop between reads, leaving the file as it was. The handle does not keep the context; each later call takes its own. `sqlite.WrapDB`, which adapts a `*sql.DB` you opened yourself, does not connect.

## SQLite

The SQLite backend wraps the pure-Go driver [gosqlite.org](https://pkg.go.dev/gosqlite.org) — no cgo, so you cross-compile with plain `go build` and ship static binaries. `Open` applies a production pragma preset (WAL, a busy timeout, foreign keys on), begins read-write transactions with `BEGIN IMMEDIATE`, and takes a filesystem path:

```go
import "liteorm.org/dialect/sqlite"

db, err := sqlite.Open(ctx, "app.db")
if err != nil {
	log.Fatal(err)
}
defer db.Close()
```

The path may also be a SQLite `file:` URI. Its path is percent-decoded (`file:my%20app.db`, `file:///var/lib/app.db`), and its query parameters configure the database instead of becoming part of the file name: SQLite's own (`mode=ro`, `cache=shared`, `vfs=…`, `immutable=1`) and the driver's (`_txlock`, `_pragma=name(value)`, `_time_format`, `_timezone`, and shorthand pragma flags such as `_busy_timeout` or `_fk`). The preset still applies, except that a pragma the URI sets keeps the URI's value and `_txlock` replaces the `BEGIN IMMEDIATE` default. A parameter the driver doesn't know (a misspelling such as `_busy_timout`) is an error from `Open`, not silently ignored; add `_strict=0` to accept unknown parameters. A parameter other than `_pragma` given two different values is an error as well, and so is setting both `_loc` and `_timezone`, which are the same setting. An in-memory URI (`file::memory:`, or `mode=memory` without `cache=shared`) behaves like `":memory:"` below.

```go
db, err := sqlite.Open(ctx, "file:app.db?mode=ro&_pragma=busy_timeout(10000)")
```

Parameters need the `file:` form. A plain path with `?name=value` behind it, which other drivers cut off or read as parameters, would be the name of a new, empty file, so `Open` refuses it, and the error gives the URI that works: `file:app.db?_busy_timeout=10000&_journal_mode=wal` for `app.db?busy_timeout=10000&journal_mode=wal`. A file that really has such a name opens as `file:app.db%3Fbusy_timeout=10000`. `sqlite.OpenEncrypted` and `vault.Open`, which take a path only, refuse parameters too; their `…Config` forms set them.

For full control over the underlying driver — a custom VFS, your own pragmas, connection pooling — pass a `gosqlite.Config` to `OpenConfig`:

```go
db, err := sqlite.OpenConfig(ctx, cfg) // cfg is a gosqlite.Config
```

The other SQLite entry points return the same `*liteorm.DB`:

| Entry point | Opens |
| --- | --- |
| `sqlite.OpenEncrypted(ctx, path, key)` / `sqlite.OpenEncryptedConfig(ctx, cfg, copts)` | a database encrypted at rest, with a 32-byte key or full cipher options; see [Encryption](encryption.md) |
| `vault.Open(ctx, path)` / `vault.OpenConfig(ctx, cfg, vopts)` | a compressed and/or encrypted single-file container, from `liteorm.org/dialect/sqlite/vault`; see [Vault](vault.md) |
| `sqlite.WrapNative(g)` | a `*gosqlite.DB` you opened yourself, typically through a VFS package; returns no error |
| `sqlite.WrapDB(db)` | a `*sql.DB` on a remote quicSQL server, for mTLS or keyring auth; returns no error (see below) |

### In-memory databases

Pass `":memory:"` as the path for an in-process database that lives as long as the handle. Every pooled connection of that handle shares it, a second `Open(":memory:")` gets its own empty database, and `Close` releases it (while a transaction, rows or a pinned connection still use it, `Close` returns an error wrapping `gosqlite.org/vfs.ErrInUse`; call it again once they have ended). It needs no file, enforces foreign keys and waits on a busy lock like a file database, and is the fast, isolated default for tests:

```go
db, err := sqlite.Open(ctx, ":memory:")
```

See [Testing](testing.md) for the one-database-per-test pattern built on this.

### Remote (quicSQL)

The same backend can connect to a remote SQLite server — [quicSQL](https://quicsql.net) — instead of a local file. A DSN that starts with a URL scheme other than `file` opens remote; a path that only contains `://` further on (`./a://b.db`) is a local file. Blank-import the driver once to register the `quicsql://` scheme; a scheme no driver registered is an error from `Open`:

```go
import _ "quicsql.net/client/sqldriver"

db, err := sqlite.Open(ctx, "quicsql://host:7777/app?transport=h2&token=…")
```

Your models and queries are unchanged. See [Remote SQLite with quicSQL](quicsql.md) for mTLS / keyring auth (`sqlite.WrapDB`) and which features work over the wire.

## Postgres

The Postgres backend runs over the native pgx API (pgxpool), giving the binary protocol scan path rather than a `database/sql` wrapper. The DSN is a libpq connection string or URL, as accepted by pgx:

```go
import "liteorm.org/dialect/postgres"

db, err := postgres.Open(ctx, "postgres://user:pass@host:5432/dbname?sslmode=verify-full")
```

See [Postgres features](postgres.md) for LISTEN/NOTIFY, typed JSONB and array predicates, and bulk insert with `CopyFrom`.

### TIMESTAMP columns

`AutoMigrate` gives a `time.Time` field a `TIMESTAMPTZ` column, which stores the instant. A `TIMESTAMP` column, in a table another program made or from `type:timestamp`, has no zone. LiteORM keeps UTC in it: a `time.Time` in any zone is stored as its wall clock in UTC and read back as the same instant. If the columns hold local time, because another program fills them, `postgres.WithTimestampLocation` names their zone:

```go
berlin, err := time.LoadLocation("Europe/Berlin")
if err != nil {
	return err
}
db, err := postgres.Open(ctx, dsn, postgres.WithTimestampLocation(berlin))
```

A `time.Time` is then stored as its wall clock in Berlin, a stored value is read back as that wall clock in Berlin, and a filter finds the rows that hold the same instant. That goes for arrays and ranges of `TIMESTAMP` too, and for no other column type. The zero time is stored as `0001-01-01 00:00:00` in any zone. The hour a clock change repeats is ambiguous: both passes are stored alike, and read back as one of the two.

A time type of your own needs the option too when it corrects the zone itself: its `Value` gives local time, and its `Scan` takes a time that arrives in UTC for local time. With UTC in the column it would shift every time it reads. Name the zone that the type assumes, for most of them `postgres.WithTimestampLocation(time.Local)`; `Scan` then gets the right instant, not in UTC, and leaves it alone.

A column that holds a mix, UTC in some rows and local time in others, has to be converted. This changes the rows that hold Berlin's time to UTC:

```sql
UPDATE events SET at = at AT TIME ZONE 'Europe/Berlin' AT TIME ZONE 'UTC' WHERE at > '0001-01-01' AND created_at < '2026-01-01'
```

`AT TIME ZONE` on a `TIMESTAMP` reads it as a time in that zone, and the second one writes that instant as UTC's wall clock. Give the condition that finds the rows to change, and run it once.

A `DATE` column gets the date the time shows in Go, whatever the option says.

The option is about what goes between Go and the database. What the server computes, such as a `default:now()` on a `TIMESTAMP` column, is local time in the `TimeZone` of the session, so name the same zone in the DSN (`timezone=Europe/Berlin`) if the database relies on that. When the columns are in different zones, name the zone on the field instead: `orm:"starts_at,tz:America/Chicago"` takes precedence over the option; see [a column in another time zone](declaring-models.md#a-column-in-another-time-zone).

### Values that don't fit a parameter

A value either reaches the database as what it is, or the statement is an error. For an integer column or parameter, a `float64` or `float32` must be a whole number: `Where("n = ?", 2.5)` on a `BIGINT` is an error, where pgx alone would cut it to 2 and find the rows with a 2. Cast the column if you want to compare the two as numbers, `n::float8 = ?`, and round in Go what you want to store. A `float64` beyond the range of a `REAL` is refused too, and so is a `[]byte` for a `UUID` that is neither its 16 bytes nor its text. What you run on the pool of `postgres.Pool` yourself follows the same rules.

### pgx's query modes

`default_query_exec_mode` in the DSN sets how pgx sends a statement. Leave it out unless a connection pooler needs another mode, which a current PgBouncer doesn't; see [behind a connection pooler](postgres.md#behind-a-connection-pooler). LiteORM stores, compares and reads a value alike in each of them.

| Mode | A statement | Round trips |
| --- | --- | --- |
| `cache_statement`, the default | is prepared once on each connection, under a name | one, and one more the first time |
| `cache_describe` | isn't prepared under a name; its types are asked for once on each connection | the same |
| `exec` | is sent with its arguments as text, without asking for their types | one |
| `simple_protocol` | is sent as one text that holds the arguments | one |

In `exec` and `simple_protocol` pgx goes by the Go type of an argument alone, which is wrong for many: a `[]byte` for a `TEXT` or `JSONB` column would arrive as `\x7b7d`. So LiteORM asks for the types there too when an argument is anything but a string, an integer, a `float64`, a boolean or NULL: once for each such statement on each connection, as `cache_describe` does. Two things are left. A number for a text column is stored as its digits, where the other modes return an error, and a boolean for a JSON column is an error; pass `json.RawMessage("true")`. In `simple_protocol` a statement with such an argument can't be several statements in one string, or one that takes no parameters, such as `ALTER TABLE`.

A `[]byte` for a `citext` column or a domain over a text type is stored as its text in every mode. pgx doesn't know such types, so LiteORM looks them up in the catalog when it connects, and again after a `CREATE EXTENSION`, `CREATE DOMAIN` or `CREATE TYPE` that you run through it. When another program creates one, connections that are open already don't know it, and store the bytes as hexadecimal, `\x6162`: open the database again before you use the type. The same happens in an array of such a type, `citext[]`; give that a `[]string`.

What you run on the pool of `postgres.Pool` yourself is pgx's own affair: there a `[]byte` in these two modes is always a `BYTEA`. `describe_exec` isn't safe behind a pooler that shares connections by the transaction.

## MySQL

The MySQL backend runs over go-sql-driver/mysql via `database/sql`. The DSN is the go-sql-driver format:

```go
import "liteorm.org/dialect/mysql"

db, err := mysql.Open(ctx, "user:pass@tcp(host:3306)/dbname?tls=true")
```

`Open` always turns on the driver's `clientFoundRows` option, and overrides `clientFoundRows=false` in the DSN: a write's rows affected is the number of rows it matched, counting a row rewritten with its current values, as on every other backend. LiteORM depends on that count, so an `Update` of an unchanged row succeeds rather than returning `liteorm.ErrNoRows`.

`Open` also always turns on `parseTime` (overriding `parseTime=false`), so `DATETIME` and `TIMESTAMP` columns scan into `time.Time`. The driver's `loc` option is the zone a `time.Time` is converted to when written and the zone a stored value is read back in; it defaults to UTC. Keep that default: the stored wall clock is then the instant, whatever the zone of the process or of the value you write. With `loc=Local`, the stored values depend on the zone of the process that wrote them. For a single column that holds local time, give its field a [`tz:` option](declaring-models.md#a-column-in-another-time-zone) instead.

The server sends the result of a query without arguments as text, in which a number of a `FLOAT` column has six digits: `16777216` is `16777200`. So that you read the number that is stored, `mysql.Open` prepares a `SELECT` without arguments the first time it runs, which is one round trip more, and always when its result has a `FLOAT` column. It doesn't under the driver option `interpolateParams=true`, which is for doing without prepared statements: there every `FLOAT` is rounded, and saving a struct you read stores the rounded number. Use `DOUBLE` columns with it, the type LiteORM gives a float field.

See [the oldest supported versions](../reference/backends.md#mysql) of MySQL and MariaDB.

**MariaDB** uses the same package and DSN. `Open` asks the server what it supports and picks the SQL to match; see [MariaDB](../reference/backends.md#mariadb) for what it lacks.

## SQL Server

The SQL Server backend runs over go-mssqldb via `database/sql`. The DSN is a `sqlserver://` URL:

```go
import "liteorm.org/dialect/mssql"

db, err := mssql.Open(ctx, "sqlserver://user:pass@host:1433?database=dbname&encrypt=true")
```

How the ids of `UNIQUEIDENTIFIER` columns are read is in [SQL Server ids](../reference/dialects.md#sql-server-ids).

### Columns that hold local time

`DATETIME2`, `DATETIME`, `SMALLDATETIME`, `DATE` and `TIME` columns have no zone. LiteORM writes a `time.Time` to them in UTC and reads them as UTC. Declare the type of a `DATE` or `TIME` column on its field (`orm:"day,type:date"`), so that a filter sends the date or the time of day alone (see [declared types](../reference/dialects.md#declared-types-on-sql-server)). If another application fills your database with local times, name their zone with `mssql.WithLocation`, which does for SQL Server what the `loc` option of the DSN does for MySQL:

```go
berlin, err := time.LoadLocation("Europe/Berlin")
if err != nil {
	return err
}
db, err := mssql.Open(ctx, dsn, mssql.WithLocation(berlin))
```

A `time.Time` is then stored as its wall clock in Berlin, a stored value is read back as that wall clock in Berlin, and a filter on a time finds the rows that hold the same instant. The zero time is stored as `0001-01-01 00:00:00` in any zone. The hour a clock change repeats is ambiguous in such a column: both passes are stored alike, and read back as one of the two. The driver's `timezone` parameter applies to reading only, and `WithLocation` overrides it.

`WithLocation` is for the whole database. When the columns are in different zones, or only some hold local time, name the zone on the field: `orm:"starts_at,tz:America/Chicago"`. That works on every backend and takes precedence over `WithLocation`; see [a column in another time zone](declaring-models.md#a-column-in-another-time-zone).

A `DATETIMEOFFSET` column has its own offset, so it stores the instant with or without the option. Declare the type on the field, and a filter on it compares instants:

```go
type Event struct {
	ID     int64
	SentAt time.Time `orm:"sent_at,type:datetimeoffset"`
}

events, err := query.Select[Event](db).Filter(query.Col[time.Time]("sent_at").Ge(since)).All(ctx)
```

Without the declared type, and in a raw fragment, which doesn't know its column, a `time.Time` that is compared is sent as a wall clock without an offset. That is right for every column without a zone and wrong for a `DATETIMEOFFSET` one, so pass the driver's type there:

```go
import mssqldriver "github.com/microsoft/go-mssqldb"

sel.Where("sent_at >= ?", mssqldriver.DateTimeOffset(since))
```

The builders know whether a value is stored or compared. A `ToRaw` argument counts as stored, so inside an expression that compares it (`CASE WHEN due_at < ? …`) pass `mssqldriver.DateTime1(t)`, which is always sent as a wall clock. In a statement you write whole (`query.Raw`, `Exec`), the clause a parameter stands in decides: the parameters of a condition or a select list are compared, those of a `VALUES` or a `SET` are stored.

## Passing options at open time

Every `Open` variant takes a trailing `...liteorm.Option`, so cross-cutting concerns are configured the same way on every backend. The common ones attach a logger, attach an [observer](observability.md), or keep bound argument values out of the statement log:

```go
db, err := sqlite.Open(ctx, "app.db",
	liteorm.WithLogger(slog.Default()), // slog statement logging
	liteorm.WithObserver(metrics),      // one seam around every statement
	liteorm.WithLogArgs(false),         // log the argument count, not the values
)
```

These options apply to the connection and to every transaction opened from it. The full list of open-time and DB options, with their effects, is in [Configuration](../reference/configuration.md).

## Driver settings and pools

The server backends take their driver settings in the DSN: TLS, timeouts and driver flags are DSN parameters. The examples above turn on verified TLS (`sslmode=verify-full`, `tls=true`, `encrypt=true`); none of the drivers verifies the server certificate by default, so set these for any remote server. `sslmode=disable` or `encrypt=disable` is for a local development server only; see [Encryption in transit](security.md#encryption-in-transit) for each driver's default and private-CA settings. Size the connection pool of any backend with the portable `liteorm.WithPool` option. A field left at zero keeps the setting as it was:

```go
db, err := mysql.Open(ctx, dsn, liteorm.WithPool(liteorm.PoolLimits{
	MaxOpen:     20,               // connections open at once
	MaxIdle:     5,                // connections kept idle
	MaxLifetime: 30 * time.Minute, // how long a connection is used
	MaxIdleTime: 5 * time.Minute,  // how long one stays idle
}))
```

Without it, the MySQL and SQL Server backends keep `database/sql`'s default pool settings. Postgres also reads its pgxpool sizing from the DSN (`pool_max_conns`, `pool_min_conns`, …), which `WithPool` overrides where its fields are non-zero, and `postgres.Pool` returns the pool. pgx has no idle cap — it keeps released connections idle up to the maximum and closes them after their idle time (`pool_max_conn_idle_time`, or `MaxIdleTime`) — so `MaxIdle` has no effect on Postgres. `stats, ok := db.Stats()` reports the resulting pool; `ok` is true on every bundled backend. On SQLite, `OpenConfig` takes a `gosqlite.Config` for a custom VFS or explicit pragma and pool control; `WithPool` overrides its pool fields where its own are non-zero:

```go
db, err := sqlite.OpenConfig(ctx, gosqlite.Config{
	Path:    "app.db",
	Pragmas: gosqlite.RecommendedPragmas(),
}, liteorm.WithLogger(logger))
```

When the server restarts, or a firewall drops connections that are idle, the pool still holds the ones it had. The MySQL driver checks a connection before it uses it again, and pgx does so for one that was idle for a second. SQL Server's driver doesn't check: there the first statement on each such connection fails, with an error such as `EOF`, and the pool opens a new one for the next. LiteORM doesn't send the statement again, since nothing says whether the server ran it. Set `MaxIdleTime` below the time after which your network drops idle connections.

## Opening from a driver configuration

Some settings don't fit in a DSN: a CA certificate embedded in the program, an access token or a password that is fetched for each connection, a custom dialer. `postgres.OpenConfig`, `mysql.OpenConfig` and `mssql.OpenConnector` take the driver's own configuration for these, and `mssql.OpenConfig` takes a small one of LiteORM's. `Open` parses its DSN and does the same, so everything this page says about `Open` holds for them too, `WithPool` and the settings LiteORM forces on (`clientFoundRows` and `parseTime` on MySQL) included. A configuration you pass is copied, never changed.

On SQL Server, `mssql.Config` has the settings most programs need, without a DSN or an import of the driver. This one trusts a CA that is embedded in the program:

```go
//go:embed ca.pem
var caPEM []byte

roots := x509.NewCertPool()
if !roots.AppendCertsFromPEM(caPEM) {
	return errors.New("ca.pem holds no certificate")
}
db, err := mssql.OpenConfig(ctx, mssql.Config{
	Host:     "db.example.com",
	Database: "app",
	User:     "app",
	Password: password, // as it is, with no escaping
	RootCAs:  roots,    // instead of the system's authorities, which nil stands for
})
```

Such a connection is always encrypted, and the server's certificate and name are always verified, so a test server with a certificate it made itself needs a DSN. `Host` is a name or an address alone: the port goes in `Port`, and a named instance needs a DSN.

For everything else the driver can do, `mssql.OpenConnector` takes one of its connectors. `msdsn.Parse` of `github.com/microsoft/go-mssqldb/msdsn` reads a DSN into a configuration to complete, and `mssqldriver.NewConnectorConfig` makes a connector of it. Change fields of its `TLSConfig` instead of replacing it, since the driver sets some that SQL Server needs.

To log in with an access token, such as one for a managed identity in Azure, give the driver a function that returns one. It is called for each connection the pool opens, so a token that expired is replaced:

```go
// mssqldriver is github.com/microsoft/go-mssqldb
connector, err := mssqldriver.NewConnectorWithAccessTokenProvider(
	"sqlserver://db.example.com:1433?database=app&encrypt=true",
	func(ctx context.Context) (string, error) { return tokens.Get(ctx) },
)
if err != nil {
	return err
}
db, err := mssql.OpenConnector(ctx, connector)
```

A connector's `SessionInitSQL` runs each time a connection is taken from the pool, so it is where a session setting such as `SET LOCK_TIMEOUT 5000` belongs.

On Postgres, start from `pgxpool.ParseConfig`, which pgx requires; `BeforeConnect` can set a password for each connection:

```go
cfg, err := pgxpool.ParseConfig("postgres://app@db.example.com:5432/app?sslmode=verify-full")
if err != nil {
	return err
}
cfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
	token, err := tokens.Get(ctx)
	cc.Password = token
	return err
}
db, err := postgres.OpenConfig(ctx, cfg)
```

On MySQL, start from the driver's `mysql.NewConfig` or `mysql.ParseDSN`:

```go
cfg := mysqldriver.NewConfig() // github.com/go-sql-driver/mysql
cfg.User, cfg.Passwd = "app", password
cfg.Net, cfg.Addr, cfg.DBName = "tcp", "db.example.com:3306", "app"
cfg.TLS = &tls.Config{RootCAs: roots, ServerName: "db.example.com"}

db, err := mysql.OpenConfig(ctx, cfg)
```

## Checking the connection

`Open` returns only once the database has answered. After that, `db.Ping(ctx)` asks again, for a health endpoint or a loop that waits for a server to come back:

```go
ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
defer cancel()
if err := db.Ping(ctx); err != nil {
	http.Error(w, "database unavailable", http.StatusServiceUnavailable)
}
```

It is a real round trip on a connection of the pool, on every backend, so it also fails when the pool has no connection to give before `ctx` ends. SQLite answers in-process, without reading the file. A ping is not logged and doesn't reach the observers. On SQL Server the driver waits up to five more seconds for a server that has stopped answering before it gives up the connection.

## Reaching the driver

Each backend hands back the driver handle behind a `*liteorm.DB` it opened, for what LiteORM does not wrap: `postgres.Pool(db)` returns the `*pgxpool.Pool`; `mysql.SQLDB(db)`, `mssql.SQLDB(db)` and `sqlite.SQLDB(db)` return the `*sql.DB` (reach the driver itself through `sql.Conn.Raw`); and `sqlite.Native(db)` returns the `*gosqlite.DB` of a database opened in-process, for the driver's own API. The second result is false for a session of another backend, a transaction or a pinned connection. The handle belongs to the `*liteorm.DB`, so close the `*liteorm.DB`, not the handle:

```go
if sqlDB, ok := mysql.SQLDB(db); ok {
	sqlDB.SetMaxIdleConns(0)
}
```

### One pool for LiteORM and other libraries

When another library works on the same database, let LiteORM open the pool and lend it. The program then has one connection limit to set, the other library gets connections with the settings LiteORM needs, and the two can [share a transaction](transactions.md#one-transaction-with-other-code). On SQLite it also keeps an in-memory database one database.

A library that wants a `*sql.DB` on Postgres gets one made from the same pool:

```go
db, err := postgres.Open(ctx, dsn, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 20}))
if err != nil {
	return err
}
defer db.Close()

pool, _ := postgres.Pool(db)
sqlDB := stdlib.OpenDBFromPool(pool) // github.com/jackc/pgx/v5/stdlib
defer sqlDB.Close()                  // leaves the pool open
```

Leave the limits of that `*sql.DB` alone. It keeps no idle connections, so each one goes back to the pool after use, and an idle connection it did keep would be one that LiteORM can't have.

## Where to next

- [Configuration](../reference/configuration.md) — every open-time option and its effect.
- [Backends](../reference/backends.md) — DSN shapes and the per-dialect capability matrix.
- [Query or ORM?](query-or-orm.md) — pick a front-end for the handle you just opened.
- [Context & session](context-session.md) — how `*DB` and a transaction both act as a `Session`.
