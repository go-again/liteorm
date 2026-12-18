# Coming from gorm

LiteORM's `orm` front-end is deliberately close to gorm in spirit — declarative models, struct tags, associations, hooks, soft delete — so most of what you know transfers. It even **reads `gorm:"..."` tags natively**, so a model carried over works without rewriting a single tag. The differences are intentional: they trade a little magic for predictability (no lazy loading, no silent pluralization, errors instead of silent no-ops). This guide maps the API and calls out what changes.

## Verb mapping

| gorm | LiteORM |
| --- | --- |
| `db.Create(&u)` | `repo.Create(ctx, &u)` |
| `db.Save(&u)` | `repo.Save(ctx, &u)` |
| `db.First(&u, id)` / `Take` | `repo.Get(ctx, id)` (→ `ErrNoRows`) |
| `db.Find(&us)` | `repo.Find(ctx)` (scoped) · or `query.Select[T](db).All(ctx)` |
| `db.Where("age > ?", n)` | `.Where("age > ?", n)` (raw) · or `.Filter(query.Col[int]("age").Gt(n))` (typed) |
| `db.Pluck("email", &out)` | `query.Pluck(ctx, query.Select[User](db), query.Col[string]("email"))` |
| `db.Updates(values)` | `repo.Update(ctx, &v)` · partial: `repo.Updates(ctx, &v, "col", ...)` |
| `db.Delete(&u)` | `repo.Delete(ctx, &u)` (soft when the model has a `soft_delete` column) |
| `db.Unscoped().Delete(&u)` | `repo.ForceDelete(ctx, &u)` |
| `db.Unscoped().Find(&us)` | `repo.IncludeDeleted().Find(ctx)` |
| (un-delete by hand) | `repo.Restore(ctx, &u)` |
| `db.FirstOrCreate` / `FirstOrInit` | `repo.FirstOrCreate(ctx, &v, conds...)` / `repo.FirstOrInit(ctx, &v, conds...)` |
| `clause.OnConflict{...}` upsert | `repo.Upsert(ctx, &v, query.OnConflict("col").DoUpdate("a", "b"))` |
| `db.Preload("Posts")` | `orm.Load[User, Post](ctx, db, users, "Posts")` (one query, N+1-safe) |
| `db.Preload("A.B")` | `orm.LoadPath[User](ctx, db, users, "A.B")` · or `orm.NewPreloader[User](db).With("A.B").Load(ctx, users)` |
| `db.Model(&u).Association("Posts").Append(...)` | `orm.Assoc[User, Post](db, "Posts", &u)` → `Append`/`Replace`/`Delete`/`Clear`/`Count` |
| `db.AutoMigrate(&A{}, &B{})` | `orm.AutoMigrateAll(ctx, db, A{}, B{})` |
| `db.Scopes(fn)` | `repo.Scopes(fn)` |
| `db.Count(&n)` | `repo.Count(ctx)` |
| `db.Transaction(func(tx) { ... })` | `liteorm.Transaction(ctx, db, func(tx) error { ... })` (auto commit/rollback; `TransactionRetry` adds retry-on-contention) |
| `db.Raw(sql).Scan(&out)` | `query.Raw[T](ctx, db, sql, args...)` |
| `gorm:"serializer:json"` field | works as-is, or `orm:"col,codec:json"` — see [field codecs](field-codecs.md) |

## What's different (and why)

- **Pluralization is opt-in, not the default.** Out of the box `User` maps to table `user`, not `users`. To keep gorm's plural names everywhere, call `orm.UsePluralTableNames(true)` once at startup (`User` → `users`) and register irregulars with `orm.RegisterPlural("person", "people")`; otherwise pin a single table with `func (User) TableName() string { return "users" }`. (Your `gorm:"..."` field tags need no change either way.)
- **`gorm:"..."` tags are read as-is.** A ported model behaves identically; you don't have to convert tags to `orm:"..."`. The one type change: a `gorm.DeletedAt` field becomes a `sql.NullTime` tagged `soft_delete` — the porter below does this for you.
- **Eager loading is explicit and N+1-safe.** There's no lazy loading; you call `orm.Load`/`LoadPath` for exactly the relations you want, and each is one batched query (the test suite asserts the query count). Touching an unloaded relation field gives the zero value, never a hidden query.
- **Keyed `Update`/`Delete` return `ErrNoRows` on no match.** Updating a missing or out-of-scope (soft-deleted) row is `liteorm.ErrNoRows`, not a silent success — so a no-op is something you can detect. (gorm reports `RowsAffected` instead.) Reach a soft-deleted row on purpose with `IncludeDeleted()`.
- **No cascade saves.** A write persists one model; you save associations explicitly (create the rows, then wire them with `orm.Assoc`). This keeps writes predictable and bulk-load-friendly.
- **Context first.** `ctx` is the first argument everywhere, instead of `db.WithContext(ctx)`.
- **Two front-ends.** For anything beyond CRUD — joins, unions, window functions, CTEs — drop to the explicit [`query`](query.md) builder on the *same* `Session`/transaction, rather than bending the ORM. A value fetched one way feeds the other.
- **Shared index names form one composite index, as in gorm.** Fields tagged `index:idx_cv_file` (or `uniqueIndex:idx_a_b`) build one index over all of them, ordered by `priority:` and then field order. gorm index sub-options LiteORM can't honour (`expression:`, `length:`, `type:`, `sort:desc`, …) are an error when the model is resolved, never part of an index name. Unnamed indexes are named `ix_<table>_<column>` / `ux_<table>_<column>` rather than gorm's `idx_<table>_<column>`, but on a database gorm created that makes no difference: `AutoMigrate` matches existing indexes by definition (columns, order, uniqueness, predicate), not by name, so it adopts gorm's indexes — including the index behind a gorm `unique` constraint — instead of adding duplicates. A gorm index the model doesn't match, such as per-column unique indexes where the model now declares one composite unique index, is listed in `orm.Diff`'s `RemovedIndexes` and offered by `orm.GenerateMigration` as a commented `DROP INDEX`.
- **A unique index on a soft-delete model is partial.** With a `soft_delete` column, `unique` / `uniqueIndex` build a unique index over live rows only (`... WHERE deleted_at IS NULL`; a functional index on MySQL), so a soft-deleted row releases its value for reuse. gorm's unique index is full: a soft-deleted row keeps its value forever. (On MariaDB and MySQL before 8.0.13, which have neither partial nor functional indexes, it stays a full unique index, as in gorm: a soft-deleted row's value can't be reused.) On a database gorm created, `AutoMigrate` keeps gorm's full index (it never drops one) and doesn't add the partial one, so the old behaviour holds until you converge it — `orm.GenerateMigration` emits the SQL, which for a `uniqueIndex` is `DROP INDEX idx_<table>_<column>;` followed by the partial `CREATE UNIQUE INDEX` (dropping the index alone is enough: the next `AutoMigrate` creates the partial one). A gorm `unique` is a table constraint (`uni_<table>_<column>`), dropped with `ALTER TABLE <table> DROP CONSTRAINT uni_<table>_<column>` on Postgres and SQL Server or `DROP INDEX` on MySQL; on SQLite it needs a table rebuild.
- **The soft-delete column is indexed.** `soft_delete` implies a plain index on its column, since every default read filters on it — the equivalent of the `index` on `gorm.Model`'s `DeletedAt`. gorm's existing `idx_<table>_deleted_at` is adopted rather than duplicated, so no SQL is needed on an upgraded database; a soft-delete table without such an index gets one on the next `AutoMigrate` (an index build at startup — see [soft delete](soft-delete.md#the-soft-delete-column-is-indexed)).
- **Normalized errors.** Constraint and not-found errors map to portable sentinels (`liteorm.ErrUniqueViolation`, `ErrNoRows` — which *is* `sql.ErrNoRows`); test with `errors.Is` or the [`Is…` helpers](errors.md).

### Transactions

`liteorm.Transaction(ctx, db, fn)` is the closure helper, like gorm's `db.Transaction` — it commits when `fn` returns nil, rolls back on an error or panic. `liteorm.TransactionRetry` adds something gorm's helper doesn't: automatic retry of the whole closure on a normalized serialization/deadlock failure. You can still drive a transaction directly (a nested `Begin` is a savepoint) when you want manual control:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
	return orm.NewRepo[User](tx).Create(ctx, &u)
})
```

See [Transactions](transactions.md).

## The automated path

You don't have to rewrite tags by hand. The codegen porter rewrites `gorm:"..."` struct tags into native `orm:"..."` tags and fixes the `gorm.DeletedAt` field, so a gorm codebase can drop the `gorm.io/gorm` dependency and read as idiomatic LiteORM:

```go
import "liteorm.org/gen"

out, notes, err := gen.PortSource(src) // src is Go source bytes; out is the rewritten file
```

`notes` flags anything to handle by hand (an embedded `gorm.Model`, dropped unsupported keys or index options). Index entries are rewritten to the native form — `index:idx_prio,priority:2` becomes `index:idx_prio:2`, `uniqueIndex:idx_a_b` becomes `uniqueindex:idx_a_b`. A field whose only unportable index option is a `where:` predicate keeps its `gorm` tag (with a note), since dropping the predicate would build a different — for a unique index, stricter — index, and the `orm` package reads the gorm `where:` natively. Other index options the `orm` package doesn't support (`length:`, `type:`, `sort:desc`, `expression:`, a `class:` other than `UNIQUE`) are dropped with a note, as the `orm` package would reject them in either tag; declare such an index in a migration. Because the `orm` package reads gorm tags natively, the port is about cleanliness and shedding the dependency — not correctness. See the runnable [`examples/gormport`](../../examples/gormport/) and the [codegen guide](codegen.md).

## See also

- [ORM models](orm.md) · [Associations](associations.md) · [Soft delete](soft-delete.md) — the declarative front-end in depth.
- [Cheat sheet](../reference/cheatsheet.md) — the whole surface at a glance.
- [Recipes](recipes.md) — common tasks, copy-paste.
