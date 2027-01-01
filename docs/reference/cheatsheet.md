# Cheat sheet

The surface on one page. Each section links to the guide that explains it. For exact signatures, see [pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org).

## Open a backend

```go
db, err := sqlite.Open(ctx, "app.db") // also sqlite.OpenEncrypted(ctx, path, key), sqlite.OpenConfig(ctx, cfg)
// or: postgres.Open(ctx, dsn) (native pgx) · mysql.Open(ctx, dsn) · mssql.Open(ctx, dsn)
// from a driver configuration: postgres.OpenConfig · mysql.OpenConfig · mssql.OpenConnector; without the driver's packages: mssql.OpenConfig
if err != nil {
	return err
}
defer db.Close()
```

`*liteorm.DB` and a transaction (`db.Begin(ctx)`) are both a `liteorm.Session` — pass either to any front-end — and a `liteorm.Transactor`, a `Session` that can begin a transaction, for a function that runs its writes as one unit whatever it is passed. See [Connecting](../guides/connecting.md) and [Backends](backends.md).

Options, the same on every `Open` (see [Configuration](configuration.md)):

| Option | Effect |
| --- | --- |
| `liteorm.WithLogger(l *slog.Logger)` | where statements are logged, at debug level; `devlog.NewHandler(os.Stderr, nil)` from `liteorm.org/log` is the colored development handler |
| `liteorm.WithLogArgs(false)` | log the argument count, not the values |
| `liteorm.WithObserver(obs...)` | `BeforeQuery` / `AfterQuery` around every statement, begin, commit and rollback, for tracing and metrics |
| `liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 20, …})` | size the connection pool (`MaxOpen`, `MaxIdle`, `MaxLifetime`, `MaxIdleTime`); `stats, ok := db.Stats()` reads its state, `db.Ping(ctx)` checks that the database answers |
| `liteorm.WithStrictScan(true)` | a read into a struct fails on a result column without a field, or a field without a column |
| `liteorm.WithNullAsZero(true)` | a `NULL` reads as the zero value of a struct field that can't hold one, instead of failing |
| `liteorm.WithOptionalRowLocks(true)` | on SQLite a query with `ForUpdate`, `ForNoKeyUpdate`, `ForShare`, `ForKeyShare`, `SkipLocked` or `NoWait` runs without the lock, instead of failing |
| `liteorm.WithClock(now)` | the clock behind automatic timestamps and soft deletes; `db.Now()` and `tx.Now()` read it |
| `mssql.WithLocation(loc)` | SQL Server only: the zone of the times in zone-less columns, UTC without it |
| `postgres.WithTimestampLocation(loc)` | Postgres only: the zone of the times in `TIMESTAMP` columns, UTC without it; a `TIMESTAMPTZ` column needs none |

## Transactions

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error { … })      // commits on nil, rolls back on an error or panic
err = liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 5}, fn)        // re-runs fn on a deadlock, serialization failure or lock timeout
v, err := liteorm.TransactionValue(ctx, db, func(tx *liteorm.Tx) (V, error) { … }) // returns fn's value once committed; TransactionRetryValue retries
err = liteorm.Transaction(ctx, db, fn, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}) // options go last, in every form
err = liteorm.Transaction(ctx, tx, fn)                                          // on a transaction: a savepoint, which takes no options
tx, err := db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable, ReadOnly: true})
sp, err := tx.Begin(ctx)                                                        // a nested Begin is a savepoint
err = db.RunPinned(ctx, func(pinned *liteorm.DB) error { … })                   // several statements on one connection
```

Share one with other code: `postgres.Tx(tx)` is LiteORM's as a `pgx.Tx`, `sqlite.SQLTx(tx)` · `mysql.SQLTx(tx)` · `mssql.SQLTx(tx)` as a `*sql.Tx`; `postgres.WrapTx(db, pgxTx)` and `WrapTx(db, sqlTx)` of the others make a `*Tx` of one that other code began. Whoever began it ends it. See [One transaction with other code](../guides/transactions.md#one-transaction-with-other-code).

End a transaction you began with `Commit(ctx)` or `Rollback(ctx)`; the closure helpers end theirs. See [Transactions](../guides/transactions.md) and [Concurrency & locking](../guides/concurrency.md).

## Models

```go
type Post struct {
	ID        int64                                       // a bare integer ID is the auto-increment key; `orm:"id,omitzero"` writes a key that is set
	AuthorID  int64        `orm:"author_id,index"`
	Slug      string       `orm:"slug,unique,notnull"`    // the first token is the column name
	Meta      Meta         `orm:"meta,codec:json"`        // a struct, slice or map stored in one column
	CreatedAt time.Time    `orm:"created_at,autocreatetime"`
	StartsAt  time.Time    `orm:"starts_at,tz:America/Chicago"` // the column holds Chicago's local time
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
	Comments  []Comment                                   // has-many through comments.post_id
}

func (Post) TableName() string { return "posts" }
```

Every tag option is in [the tag grammar](../guides/declaring-models.md#the-tag-grammar). Codecs: `json`, `text`, `gob` and `unixtime` are built in; register your own with `codec.Register(name, codec.Func(enc, dec))` (see [Field codecs](../guides/field-codecs.md)). Hooks: `BeforeCreate`, `AfterCreate` and the same pair for `Update`, `Delete` and `Save`, plus `AfterFind` (see [Hooks](../guides/hooks.md)).

## `orm.Repo[T]` — the declarative repository

`repo := orm.NewRepo[T](sess)`. Full method surface (see [ORM](../guides/orm.md), [soft delete](../guides/soft-delete.md)):

| Group | Methods |
| --- | --- |
| Create | `Create` · `CreateMany(vs, n)` · `CreateWithRelations(v)` (with the rows in its has-many, has-one and many-to-many fields) |
| Insert-or-update | `Save` (by identity) · `Upsert(v, query.OnConflict(...).DoUpdate(...))` or `.DoNothing()` or `.Set(assignments...)`, with `.Filter(preds...)` only a row that meets them, else `ErrNoRows` (not MySQL/MariaDB) · `UpsertMany(vs, n, oc)` · `CreateIfAbsent(v, "user_id", "client_id")` (→ `created`, exact for callers at the same time) · `CreateManyIfAbsent(vs, n, "slug")` (→ how many it stored) · `FirstOrCreate(v, conds...)` · `FirstOrInit(v, conds...)` (no write) |
| Read by key | `Get(key...)` (→ `ErrNoRows`) · `GetMany(keys...)` (batch, single-PK) |
| Read (scoped) | `Find` · `First` · `Count` · `Exists` · `FindInBatches(n, fn)` |
| Read scopes (chain, return a view) | `Where` · `Filter(preds...)` · `OrderBy(query.Asc/Desc/RawOrderTerm)` · `Limit` · `Offset` · `Scopes(...)` · `IncludeDeleted` · `OnlyDeleted` |
| Update | `Update` · `UpdateOnly(v, cols...)` (partial) |
| Delete | `Delete` · `Where(...).DeleteMatching(ctx)` (every matching row, soft if the model is, no hooks) · `ForceDelete` · `Restore` (un-soft-delete) |
| Write scoping (return a view) | `Only(cols...)` · `Omit(cols...)` |

Keyed `Update`/`UpdateOnly`/`Save`/`Delete`/`ForceDelete`/`Restore` stay in the view: they add the conditions of `Where`/`Filter`/`Scopes` to the key, return `liteorm.ErrNoRows` when no row matches, and refuse a view with an order, limit or other clause. Inserts ignore the conditions; an `Upsert` that can update (not `DoNothing`) is an error on a view that has any. `Create`/`Update`/`Delete` fire [hooks](../guides/hooks.md).

## Associations (orm)

`repo.Preload("Field", opts...).Preload("A.B").Get(ctx, id)` — rows with their relations, one more query for each; before `Find`, `First`, `Get`, `GetMany`, `FindInBatches`, `FirstOrCreate`, `FirstOrInit`. For rows you have:

`orm.Load[P, C](ctx, sess, parents, "Field", opts...)` — one batched query, N+1-safe; a to-many field without rows becomes an empty, non-nil slice; `opts`: `LoadWhere("...", args...)`, `LoadOrderBy(query.Asc(col))`, `LoadIncludeDeleted()` (soft-deleted related rows are skipped otherwise). Nested: `orm.LoadPath[P](ctx, sess, roots, "A.B", opts...)` or `orm.NewPreloader[P](sess).With("A").With("B.C", opts...).Load(ctx, roots)`, `LoadOne(ctx, &root)` for one row; an order or filter applies to the path's last level. Write the non-owner side with `rel, err := orm.AssociationOf[P, C](sess, &owner, "Field")` → `rel.Attach`/`Detach`/`Replace`/`Clear`/`Count`; m2m primitives `orm.Attach`/`orm.Detach`. See [Associations](../guides/associations.md).

## Schema & migrations

```go
orm.AutoMigrate[T](ctx, sess, orm.WithForeignKeys())   // one model (opt-in FK constraints)
// `orm:"fk:user_id,ondelete:cascade"` on a relation field: one constraint, with its action
orm.AutoMigrateAll(ctx, sess, []any{A{}, B{}, C{}})    // a whole set, in argument order (referenced tables first); options follow the models
orm.AutoMigrateAll(ctx, sess, models, orm.WithMissingForeignKeys())        // add the foreign keys that existing tables lack (not on SQLite; default: left, with a warning)
orm.AutoMigrateAll(ctx, sess, models, orm.WithReplaceChangedIndexes())     // replace live indexes that differ from the model's (default: left, with a warning)
orm.AutoMigrateAll(ctx, sess, models, orm.WithChangedIndexReport(func(c orm.IndexChange) { … })) // be told of each one left in place
orm.AutoMigrate[T](ctx, sess, orm.WithPreviousTableNames("old_name")) // adopt a renamed table (or a PreviousTableNames() method)
```

Unique indexes of a soft-delete model cover live rows only, so a deleted row frees its value; `orm:"slug,uniqueindex::includedeleted"` (named: `uniqueindex:name:includedeleted`) covers every row (see [soft delete](../guides/soft-delete.md#keeping-the-value-of-a-deleted-row-taken)).

Naming: `orm.UseNamingStrategy(orm.GormNaming)` (default `orm.NativeNaming`) is for opening a database gorm created; a field carrying a `gorm:` tag takes gorm's column name whatever the setting (see [Conventions](../guides/conventions.md#column-naming)). `AutoMigrate` refuses to add a column that is another naming of an existing one. The first `orm:"..."` tag token is the column name (`orm:",pk"`, not `orm:"pk"`; `orm:"column:index"` for a name that is also an option).

Reviewable changes: `orm.Diff[T]` → `Changes{Added, Removed, Changed, AddedIndexes, ChangedIndexes, RemovedIndexes}`; `orm.GenerateMigration[T]` → up/down SQL (executes nothing). Introspect: `orm.IntrospectColumnTypes` / `IntrospectColumns` / `IntrospectAllColumns` / `IntrospectIndexes` / `IntrospectAllForeignKeys` / `IntrospectTables`. Runner — `migrate.New(sess)` → `Up`/`UpTo`/`Rollback`/`DownTo`/`Status`/`Version`/`Force`; `migrate.Load(fs.FS)`; `migrate.WritePair(dir, ver, name, up, down)` (never overwrites a file). See [Migrations](../guides/migrations.md).

## `query` — the explicit builder

`query.Select[T](sess)` then a terminal (see [Query builder](../guides/query.md)):

| Group | Surface |
| --- | --- |
| Terminals | `All` · `First` · `Count` · `Exists` · `Iter` (stream, `iter.Seq2`) |
| Filter / order / page | `Where(frag, args...)` · `Filter(preds...)` · `OrderBy(Asc/Desc/RawOrderTerm)` (`.NullsFirst()` / `.NullsLast()` on `Asc`/`Desc`) · `Limit` · `Offset` · `Distinct` / `DistinctOn` |
| Joins | `InnerJoin` · `LeftJoin` · `RightJoin` · `FullJoin` · `CrossJoin` · `Join` · `JoinAs` · `JoinSubquery` · `JoinLateral` |
| Group | `GroupBy(Expr/RawExpr)` · `Having` |
| Set ops | `Union` / `UnionAll` · `Intersect`(`All`) · `Except`(`All`) |
| Locking | `ForUpdate` · `ForNoKeyUpdate` · `ForShare` · `ForKeyShare` · `SkipLocked` · `NoWait` (the last of the two wins); an error on SQLite without `liteorm.WithOptionalRowLocks(true)` |
| CTE / subquery source | `WithCTE` · `WithRecursiveCTE` · `From` · `query.FromSubquery` |
| Project / scalar | `Project` · `ProjectExprs(fields...)` for a subquery · `query.Pluck(ctx, b, col)` → `[]V` · `query.Into[T,R](ctx, b, fields...)` |
| Aggregates | `query.Sum/Avg/Min/Max/CountCol(ctx, b, col)` · `SumAs`/`AvgAs`/`CountDistinctAs`/... in `Into` |
| Window / scalar subq | `RowNumber`/`Rank`/`DenseRank`/`Lag`/`Lead`/`WindowSum`...`.Over(query.NewWindow()..., alias)` · `SubqueryAs` |
| Query plan | `ExplainPlan(ctx)` → `*liteorm.Plan` (SQLite, local or remote; else `ErrUnsupported`) · `liteorm.ExplainPlan(ctx, sess, sql, args...)` · `sqlite.ExplainPlanNative` — see [query plans](../guides/performance.md#inspecting-a-query-plan) |

Predicates: `query.Col[V]("col").Eq/Ne/Gt/Ge/Lt/Le/In/NotIn/Like/IsNull/IsNotNull` · `query.And/Or/Not` · `query.RawPredicate("sql", args...)` (a raw condition for `Filter`, `Or` and `Not`; a column token among its args, or those of `Where`, `Having` and the joins, is written as its name) · `Exists`/`NotExists` · `query.JSON(...).Key(...)` (key extraction on SQLite and Postgres; `.ContainsJSON` on Postgres) / Postgres `query.Array[E](...)` (`ContainsAll` · `ContainedBy` · `Overlaps` · `Has`).

CRUD, with the defaults and keys of the tags as in `orm`: `query.NewRepo[T](sess)` → `Insert` · `InsertMany` (bulk) · `Get` · `Find(preds...)` · `Update` · `Delete` (both `ErrNoRows` when no row has the key) · `InsertIfAbsent(v, "url")` (→ `inserted`) · `InsertManyIfAbsent(vs, "url")` (→ how many it stored) · `Upsert` · `UpsertMany` (bulk). Multi-row writes: `query.Update[T](sess).Set(assignments...).Where/Filter(...).Exec(ctx)` (returns affected count), with `query.Col[V]("col").To(v)/ToNull()/ToRaw(sql, args...)/Inc(n)/Dec(n)` as assignments, in an upsert's `OnConflict(...).Set(...)` too (a column token among `ToRaw`'s arguments is the stored value, `col.Proposed()` the one being inserted), and `query.Delete[T](sess)...Exec`; `.Table(name)` on either writes another table with the same columns. `INSERT … SELECT`: `query.InsertFrom[T](sess, query.Select[S](sess)...).Set(col.To(v), col.ToRaw("?", sourceCol)...).OnConflict(query.OnConflict("k").DoNothing()).Exec(ctx)` (→ rows inserted, or updated with a `DoUpdate`/`Set` on the conflict) or `.Returning(ctx)`. Escape hatches: `query.Raw[T](ctx, sess, sql, args...)` for rows into a struct (the backend's placeholders), `query.RawWithMarkers[T]` and `query.ExecWithMarkers` for a whole statement with `?` markers on every backend, `db.QueryRow(ctx, sql, args...).Scan(&a, &b)` for one row by hand.

## SQLite extras

| Feature | Surface |
| --- | --- |
| [Search](../guides/sqlite-search.md) | declare `vec:"dim=384"` / `fts:""` tags or a `SearchIndexes()` method; `search.For[T](sess)` → `Vector(ctx, vec, k)` · `FullText(ctx, search.Term("go"), k)` · `Hybrid(ctx, vec, q, k)`, each returning `[]search.Hit[T]` · `search.Rebuild[T](ctx, sess)` · `sqlite.Regexp(col, re)` · `sqlite.Rowid()` |
| [Large objects](../guides/large-objects.md) | an `orm.LOB` field; `lob.OpenWriter` · `lob.WriteFrom` · `lob.OpenReader` · `lob.Drop` · `lob.InTx` · `lob.NewVersion` |
| [Changesets](../guides/sqlite-changeset.md) | `changeset.Capture` · `Apply` · `Invert` · `Concat` |
| [Encryption](../guides/encryption.md) | `sqlite.OpenEncrypted(ctx, path, key)` |
| [Vault](../guides/vault.md) | `vault.Open(ctx, path)` · `vault.OpenConfig(ctx, cfg, vault.Options{…})`: a compressed and/or encrypted file |
| [Remote](../guides/quicsql.md) | `sqlite.Open(ctx, "quicsql://…")` · `sqlite.WrapDB(sqlDB)` |
| Driver access | `sqlite.Native(db)` · `sqlite.SQLDB(db)` · `sqlite.PinNative(ctx, db)` / `sqlite.PinConn(ctx, db)`, which hand you one connection until you call `release` |

On Postgres: `postgres.Listen`, `postgres.Notify`, `postgres.Pool` (see [Postgres features](../guides/postgres.md)).

## Errors

| Sentinel | Raised by |
| --- | --- |
| `liteorm.ErrNoRows` (is `sql.ErrNoRows`) | a single-row read, or a write by key, that matched nothing |
| `liteorm.ErrUnique` · `ErrForeignKey` · `ErrNotNull` · `ErrCheck` · `ErrExclusion` (Postgres) | a constraint |
| `liteorm.ErrDeadlock` · `ErrSerialization` · `ErrLockTimeout` | contention: retry the transaction |
| `liteorm.ErrReadOnly` · `ErrInvalidArgument` | a write that can't be accepted · a value the databases disagree on |
| `liteorm.ErrUnknownResult` | the connection broke during the `COMMIT`: the transaction is stored or not; not retryable |
| `liteorm.ErrPermission` · `ErrAuthentication` | the user may not do that · the server refused the login |
| `liteorm.ErrManagedTransaction` | `Commit` or `Rollback` inside a `Transaction` function, or on a transaction made by `WrapTx` |
| `liteorm.ErrUnsupported` | something the backend lacks; `ErrNoTransactions`, `ErrNoConnPinning`, `ErrNoPing` and `sqlite.ErrUnsupportedSession` match it too |
| `sql.ErrTxDone` · `sql.ErrConnDone` | a finished transaction · a released pinned handle |
| `query.ErrUnfilteredWrite` | an `Update` or `Delete` builder, or `DeleteMatching`, with no filter |
| `orm.ErrAdoptionContended` | `WithPreviousTableNames` while other sessions keep changing the tables |
| `search.ErrNoIndex` · `lob.ErrNotAllocated` · `postgres.ErrListenerClosed` | a model without a search index · a large object never written · a closed `Listener` |

Test with `errors.Is(err, …)` or the helpers: `liteorm.IsUniqueViolation` · `IsForeignKeyViolation` · `IsNotNullViolation` · `IsCheckViolation` · `IsExclusionViolation` · `IsNoRows` · `IsRetryable` (deadlock/serialization/lock timeout). `v, ok := liteorm.ViolationOf(err)` gives the `Table`, `Constraint` and `Columns` of a broken constraint, as far as the database reports them. See [Errors](../guides/errors.md).

## See also

- [Getting started](../getting-started.md) · [Recipes](../guides/recipes.md) (common tasks) · [Coming from gorm](../guides/from-gorm.md)
- [Backends](backends.md) · [Dialects](dialects.md)
