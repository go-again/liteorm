# Cheat sheet

The whole surface on one screen. Each row links to the guide that explains it. For exact signatures, see [pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org).

## Open a backend

```go
db, err := sqlite.Open(ctx, "app.db") // also sqlite.OpenEncrypted(ctx, path, key), sqlite.OpenConfig(ctx, cfg)
// or: postgres.Open(ctx, dsn) (native pgx) · mysql.Open(ctx, dsn) · mssql.Open(ctx, dsn)
if err != nil {
	return err
}
defer db.Close()
```

`*liteorm.DB` and a transaction (`db.Begin(ctx)`) are both a `liteorm.Session` — pass either to any front-end. See [Connecting](../guides/connecting.md) and [Backends](backends.md).

## `orm.Repo[T]` — the declarative repository

`repo := orm.NewRepo[T](sess)`. Full method surface (see [ORM](../guides/orm.md), [soft delete](../guides/soft-delete.md)):

| Group | Methods |
| --- | --- |
| Create | `Create` · `CreateInBatches(vs, n)` |
| Insert-or-update | `Save` (by identity) · `Upsert(v, query.OnConflict(...).DoUpdate(...))` or `.DoNothing()` · `FirstOrCreate(v, conds...)` · `FirstOrInit(v, conds...)` (no write) |
| Read by key | `Get(keys...)` (→ `ErrNoRows`) · `GetByKeys(keys...)` (batch, single-PK) |
| Read (scoped) | `Find` · `First` · `Count` · `Exists` · `FindInBatches(n, fn)` |
| Read scopes (chain, return a view) | `Where` · `Filter(preds...)` · `OrderBy(query.Asc/Desc/OrderExpr)` · `Limit` · `Offset` · `Scopes(...)` · `IncludeDeleted` · `OnlyDeleted` |
| Update | `Update` · `Updates(v, cols...)` (partial) |
| Delete | `Delete` · `ForceDelete` · `Restore` (un-soft-delete) |
| Write scoping (return a view) | `Select(cols...)` · `Omit(cols...)` |

Keyed `Update`/`Delete`/`Restore` return `liteorm.ErrNoRows` when no row matches. `Create`/`Update`/`Delete` fire [hooks](../guides/hooks.md).

## Associations (orm)

`orm.Load[P, C](ctx, sess, parents, "Field", opts...)` — one batched query, N+1-safe; `opts`: `LoadWhere("...", args...)`, `LoadOrderBy("...")`, `LoadIncludeDeleted()` (soft-deleted related rows are skipped otherwise). Nested: `orm.LoadPath[P](ctx, sess, roots, "A.B", opts...)` or `orm.NewPreloader[P](sess).With("A").With("B.C", opts...).Load(ctx, roots)`. Write the non-owner side with `orm.Assoc[P, C](sess, "Field", &owner)` → `Append`/`Delete`/`Replace`/`Clear`/`Count`; m2m primitives `orm.Attach`/`orm.Detach`. See [Associations](../guides/associations.md).

## Schema & migrations

```go
orm.AutoMigrate[T](ctx, sess, orm.WithForeignKeys())   // one model (opt-in FK constraints)
orm.AutoMigrateAll(ctx, sess, []any{A{}, B{}, C{}})    // a whole set, in argument order (referenced tables first); options follow the models
orm.AutoMigrateAll(ctx, sess, models, orm.WithReplaceChangedIndexes())     // replace live indexes that differ from the model's (default: left, with a warning)
orm.AutoMigrateAll(ctx, sess, models, orm.WithChangedIndexReport(func(c orm.IndexChange) { … })) // be told of each one left in place
orm.AutoMigrate[T](ctx, sess, orm.WithPreviousTableNames("old_name")) // adopt a renamed table (or a PreviousTableNames() method)
```

Naming: `orm.UseNamingStrategy(orm.GormNaming)` (default `orm.NativeNaming`) gives gorm's exact column and table names; a field carrying a `gorm:` tag always gets gorm's column name (per field, not per model). Inferred relation keys accept the native or gorm name (`gpu_id` / `gp_uid`) and error if neither or both exist. `AutoMigrate` refuses to add a column that is another naming of an existing one. The first `orm:"..."` tag token is the column name (`orm:",pk"`, not `orm:"pk"`; `orm:"column:index"` for a name that is also an option).

Reviewable changes: `orm.Diff[T]` → `Changes{Added, Removed, Changed, AddedIndexes, ChangedIndexes, RemovedIndexes}`; `orm.GenerateMigration[T]` → up/down SQL (executes nothing). Introspect: `orm.IntrospectColumns` / `IntrospectColumnsFull` / `IntrospectIndexes` / `IntrospectTables`. Runner — `migrate.New(sess)` → `Up`/`UpTo`/`Rollback`/`DownTo`/`Status`/`Version`/`Force`; `migrate.Load(fs.FS)`; `migrate.WritePair(dir, ver, name, up, down)` (never overwrites a file). See [Migrations](../guides/migrations.md).

## `query` — the explicit builder

`query.Select[T](sess)` then a terminal (see [Query builder](../guides/query.md)):

| Group | Surface |
| --- | --- |
| Terminals | `All` · `First` · `Count` · `Exists` · `Iter` (stream, `iter.Seq2`) |
| Filter / order / page | `Where(frag, args...)` · `Filter(preds...)` · `OrderBy(Asc/Desc/OrderExpr)` (`.NullsFirst()` / `.NullsLast()` on `Asc`/`Desc`) · `Limit` · `Offset` · `Distinct` / `DistinctOn` |
| Joins | `InnerJoin` · `LeftJoin` · `RightJoin` · `FullJoin` · `CrossJoin` · `Join` · `JoinSub` · `JoinLateral` |
| Group | `GroupBy(Expr/RawExpr)` · `Having` |
| Set ops | `Union` / `UnionAll` · `Intersect`(`All`) · `Except`(`All`) |
| Locking | `ForUpdate` · `ForShare` · `SkipLocked` · `NoWait` (the last of the two wins) |
| CTE / subquery source | `WithCTE` · `WithRecursiveCTE` · `From` · `query.FromSubquery` |
| Project / scalar | `Project` · `query.Pluck(ctx, b, col)` → `[]V` · `query.Into[T,R](ctx, b, fields...)` |
| Aggregates | `query.Sum/Avg/Min/Max/CountCol(ctx, b, col)` · `SumAs`/`AvgAs`/... in `Into` |
| Window / scalar subq | `RowNumber`/`Rank`/`DenseRank`/`Lag`/`Lead`/`WindowSum`...`.Over(query.NewWindow()..., alias)` · `ScalarSubquery` |
| Query plan | `ExplainPlan(ctx)` → `*liteorm.Plan` (SQLite, local or remote; else `ErrUnsupported`) · `liteorm.ExplainPlan(ctx, sess, sql, args...)` · `sqlite.ExplainPlanNative` — see [query plans](../guides/performance.md#inspecting-a-query-plan) |

Predicates: `query.Col[V]("col").Eq/Ne/Gt/Ge/Lt/Le/In/NotIn/Like/IsNull/IsNotNull` · `query.And/Or/Not` · `Exists`/`NotExists` · `query.JSON(...).Key(...)` (key extraction on SQLite and Postgres; `.ContainsJSON` on Postgres) / Postgres `query.Array[E](...)` (`ContainsAll` · `ContainedBy` · `Overlaps` · `Has`).

CRUD: `query.NewRepo[T](sess)` → `Insert` · `InsertMany` (bulk) · `Get` · `Find(preds...)` · `Update` · `Delete` (both `ErrNoRows` when no row has the key) · `Upsert`. Multi-row writes: `query.Update[T](sess).Set/SetExpr(...).Where/Filter(...).Exec(ctx)` (returns affected count) and `query.Delete[T](sess)...Exec`. Escape hatches: `query.Raw[T](ctx, sess, sql, args...)` for rows into a struct, `db.QueryRowContext(ctx, sql, args...).Scan(&a, &b)` for one row by hand.

## Errors

```go
liteorm.ErrNoRows · ErrUnique · ErrForeignKey · ErrNotNull · ErrCheck · ErrDeadlock · ErrSerialization · ErrLockTimeout · ErrReadOnly · ErrInvalidArgument · ErrUnsupported
```

Test with `errors.Is(err, …)` or the helpers: `liteorm.IsUniqueViolation` · `IsForeignKeyViolation` · `IsNotNullViolation` · `IsCheckViolation` · `IsNoRows` · `IsRetryable` (deadlock/serialization/lock timeout). See [Errors](../guides/errors.md).

## See also

- [Getting started](../getting-started.md) · [Recipes](../guides/recipes.md) (common tasks) · [Coming from GORM](../guides/from-gorm.md)
- [Backends](backends.md) · [Dialects](dialects.md)
