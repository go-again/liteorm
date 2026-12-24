# Performance

LiteORM is fast because of what it doesn't repeat: reflection over a model type happens once and is cached, a result set is streamed when you don't need it all, and many rows go in one statement instead of one round trip each. This guide covers the knobs that matter in production — the cached predicate and scan path, streaming with `iter.Seq2`, bulk insert, connection-pool visibility, and SQLite pragma tuning.

## Reflection once per type

Typed predicates are the fast path. `query.Col[V]("...")` operators build SQL through `internal/sqlgen` without walking your struct's tags on each query — the column set is resolved once per type by reflection and cached, and building a `WHERE` clause is string assembly over that cache, not a walk of struct tags. Row scanning uses a scan plan that is likewise computed once per type and reused, so a tight read loop pays no repeated reflection cost.

```go
// The column check is a lookup in the cached column set; it renders "price" > ?.
hot, err := query.Select[Product](db).
	Filter(query.Col[float64]("price").Gt(threshold)).
	OrderBy(query.Asc(query.Col[float64]("price"))).
	All(ctx)
```

The practical guidance: for a genuinely hot query, prefer the `query` builder's typed predicates. The declarative `orm` layer is convenient for CRUD, and you can drop to `query` on the *same* `Session` for the paths that need to be lean — the two front-ends share one core, so mixing them costs nothing (see [Query or ORM?](query-or-orm.md)).

## Stream instead of buffering: iter.Seq2 vs FindInBatches

`All(ctx)` materializes every row; for a large scan, stream it with the `query` builder's `Iter` (an `iter.Seq2[T, error]`, one row in flight at a time) or, on the `orm` repository, work through it a batch at a time with `FindInBatches`:

```go
for p, err := range query.Select[Product](db).Filter(active).Iter(ctx) {
	if err != nil {
		return err
	}
	process(p)
}
```

See [All, Iter or FindInBatches](query-streaming.md#all-iter-or-findinbatches) for when to use which.

## Bulk insert

Inserting rows one at a time is a round trip per row. `query`'s `InsertMany` and `orm`'s `CreateInBatches` collapse a slice into few statements, and on Postgres `InsertMany` on a `*liteorm.DB` uses `COPY`:

```go
err := query.NewRepo[Product](db).InsertMany(ctx, products)     // COPY on Postgres, else chunked VALUES
err = orm.NewRepo[Product](db).CreateInBatches(ctx, ptrs, 1000) // hooks and timestamps per row, all or nothing
```

`InsertMany` on a `*liteorm.DB` and `CreateInBatches` are both all or nothing: a slice that takes several `INSERT`s runs them in one transaction. See [bulk insert](query-writing.md#bulk-insert) and [batches](crud.md#batches-createinbatches-and-findinbatches) for the chunking, atomicity and key read-back rules. `UpsertMany` and `UpsertInBatches` do the same for [upserts](query-writing.md#upsert).

## Connection-pool visibility

`DB.Stats()` reports connection-pool health, so you can alarm on saturation or feed the numbers to your metrics:

```go
stats, ok := db.Stats()
if ok {
	log.Printf("open=%d inuse=%d idle=%d waited=%d for %s",
		stats.OpenConnections, stats.InUse, stats.Idle,
		stats.WaitCount, stats.WaitDuration)
}
```

The signature is `Stats() (PoolStats, bool)`; the `bool` is `false` for a backend whose driver exposes no pool. `PoolStats` mirrors `database/sql.DBStats` field-for-field — `MaxOpenConnections`, `OpenConnections`, `InUse`, `Idle`, `WaitCount`, `WaitDuration`, and the idle/lifetime-close counters — and it is reported uniformly whether the backend is `database/sql`-based (SQLite, MySQL, SQL Server) or the pgx pool (Postgres). A rising `WaitCount` / `WaitDuration` means the pool is a bottleneck: raise the max-open limit or shorten the work holding connections. Sample it on an interval; it's a cheap snapshot, not an event stream.

## Inspecting a query plan

To see whether a query uses an index, ask for its plan instead of guessing. `SelectBuilder.ExplainPlan` builds the same SQL `All` would run and returns its plan without running the query; `liteorm.ExplainPlan(ctx, sess, sql, args...)` does the same for a SQL string you wrote:

```go
plan, err := query.Select[User](db).
	Filter(query.Col[string]("city").Eq("Oslo")).
	OrderBy(query.Asc(query.Col[string]("name"))).
	ExplainPlan(ctx)
if err != nil {
	return err
}
fmt.Println(plan)
// QUERY PLAN
// |--SEARCH user USING INDEX ix_user_city (city=?)
// `--USE TEMP B-TREE FOR ORDER BY
```

The result is a `*liteorm.Plan`: a tree of `PlanNode`s (`ID`, `Parent`, `Detail`, `Children`) whose `String` renders it the way the sqlite3 shell does. A `SCAN` of a large table where you expected a `SEARCH … USING INDEX`, or a `USE TEMP B-TREE` for an `ORDER BY`, is the usual sign that an [index](indexes-constraints.md) is missing.

Query plans are a SQLite feature here. Both calls run `EXPLAIN QUERY PLAN` as ordinary SQL through the session, so they work on a local SQLite database, inside a transaction, and on a remote [quicSQL](quicsql.md) session. On Postgres, MySQL and SQL Server they return an error matching `liteorm.ErrUnsupported` before any SQL runs; run that server's own `EXPLAIN` through [`query.Raw`](query-raw.md) there. On a local SQLite database, `sqlite.ExplainPlanNative(ctx, db, sql, args...)` returns the same `*liteorm.Plan` by preparing the statement once and switching it to plan mode, with no second prepare; it needs SQLite 3.46 or newer and refuses any other session with an error wrapping `sqlite.ErrUnsupportedBackend`.

## SQLite pragma and WAL tuning

`sqlite.Open` already applies a production preset: WAL journal mode, a 5-second busy timeout, and foreign-key enforcement (`gosqlite.RecommendedPragmas()`), and it begins read-write transactions with `BEGIN IMMEDIATE`. WAL is the important one for concurrency — it lets readers proceed while a writer is active, which the default rollback journal does not. For most applications the default is the right choice and needs no tuning.

When you need to tune further — a longer busy timeout under heavy write contention, a relaxed `synchronous` for a rebuildable cache, a larger page cache, in-memory temp tables — open with `sqlite.OpenConfig` and a `gosqlite.Config`:

```go
import gosqlite "gosqlite.org"

db, err := sqlite.OpenConfig(ctx, gosqlite.Config{
	Path: "app.db",
	Pragmas: gosqlite.Pragmas{
		JournalMode: gosqlite.JournalWAL,
		BusyTimeout: 10 * time.Second,
		Synchronous: gosqlite.SynchronousNormal, // WAL-safe, faster than FULL; an authenticated vault refuses it
		ForeignKeys: true,
		TempStore:   gosqlite.TempStoreMemory,
	},
})
```

`Config` also carries the pool sizing (`MaxOpenConns`, `MaxIdleConns`, `ConnMaxLifetime`) that feeds the `Stats()` numbers above. SQLite is a single-writer database: WAL removes reader/writer contention but writes still serialize, and since a read-write transaction takes the write lock when it begins, the busy timeout is what keeps a concurrent writer from failing immediately under load — raise it before you reach for anything exotic. See [concurrency & locking](concurrency.md) for the single-writer model and retry patterns.

## Keep observability cheap

With no observer registered and statement logging above debug, LiteORM allocates no per-statement event and runs the query straight through — observability has zero cost when idle. Turn debug [logging](logging.md) on for development and leave it off in production, and reach for an [observer](observability.md) only where you want metrics or tracing; both are opt-in and neither is on the default path.

## See also

- [Streaming & aggregates](query-streaming.md) — `Iter`, `Pluck`, and aggregate terminals.
- [Writing data](query-writing.md) — the insert / bulk-insert / upsert surface in full.
- [Concurrency & locking](concurrency.md) — SQLite single-writer, retry on contention.
- [Observability](observability.md) — the zero-overhead observer seam and pool-stats sampling.
