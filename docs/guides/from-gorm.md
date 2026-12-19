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
| `gorm:"serializer:json"` field | works as-is, a struct or slice-of-struct field included, or `orm:"col,codec:json"` (what the porter writes) — see [field codecs](field-codecs.md) |
| `gorm:"-:migration"` field | works as-is, or `orm:"col,nomigrate"`: read and written, never created by `AutoMigrate` |
| `gorm:"->"`, `gorm:"<-:create"`, `gorm:"<-:update"` permissions | work as-is: read-only, written on create only, written on update only; `orm:"col,readonly"` / `orm:"col,writeonly"` are the read-only and write-only forms |

## What's different (and why)

- **Table names are singular by default.** Out of the box `User` maps to table `user`, not `users`. To open a database gorm created, either switch to gorm's names with `orm.UseNamingStrategy(orm.GormNaming)` or pin each table with `func (User) TableName() string { return "users" }` — see [names: opening a gorm database](#names-opening-a-gorm-database).
- **A changed table name keeps its data only when you declare the old one.** If a ported model ends up with a different table name than gorm gave it (a new `TableName()`, or a naming strategy other than gorm's), `AutoMigrate` would create an empty table next to the gorm one. Declare gorm's name and the existing table is renamed instead, rows, ids and foreign keys included: `func (User) PreviousTableNames() []string { return []string{"users"} }`, or `orm.AutoMigrate[User](ctx, db, orm.WithPreviousTableNames("users"))`. If a build already ran without the declaration and left an empty table under the new name, that empty table is dropped first; if the new table already holds rows it is an error, never a merge — see [Renaming a model's table](migrations.md#renaming-a-models-table).
- **`gorm:"..."` tags are read as-is.** A gorm-tagged model keeps its column names; you don't have to convert tags to `orm:"..."`. The one type change: a `gorm.DeletedAt` field becomes a `sql.NullTime` tagged `soft_delete` — the porter below does this for you.
- **In an `orm:"..."` tag the first token is the column name.** gorm's `gorm:"primaryKey;autoIncrement"` is all options; the `orm` equivalent is `orm:"id,pk,autoincrement"` (or `orm:",pk,autoincrement"` to keep the default name). A tag that starts with an option, such as `orm:"pk,autoincrement"` or `orm:"type:text"`, is rejected with a did-you-mean error before any SQL runs. For a column genuinely named like an option, write `orm:"column:index"` — see [the tag grammar](declaring-models.md#the-tag-grammar).
- **Eager loading is explicit and N+1-safe.** There's no lazy loading; you call `orm.Load`/`LoadPath` for exactly the relations you want, and each is one batched query (the test suite asserts the query count). Touching an unloaded relation field gives the zero value, never a hidden query.
- **Keyed `Update`/`Delete` return `ErrNoRows` on no match.** Updating a missing or out-of-scope (soft-deleted) row is `liteorm.ErrNoRows`, not a silent success — so a no-op is something you can detect. (gorm reports `RowsAffected` instead.) Reach a soft-deleted row on purpose with `IncludeDeleted()`.
- **No cascade saves.** A write persists one model; you save associations explicitly (create the rows, then wire them with `orm.Assoc`). This keeps writes predictable and bulk-load-friendly.
- **Context first.** `ctx` is the first argument everywhere, instead of `db.WithContext(ctx)`.
- **Two front-ends.** For anything beyond CRUD — joins, unions, window functions, CTEs — drop to the explicit [`query`](query.md) builder on the *same* `Session`/transaction, rather than bending the ORM. A value fetched one way feeds the other.
- **Shared index names form one composite index, as in gorm.** Fields tagged `index:idx_cv_file` (or `uniqueIndex:idx_a_b`) build one index over all of them, ordered by `priority:` and then field order. gorm index sub-options LiteORM can't honour (`expression:`, `length:`, `type:`, `sort:desc`, …) are an error when the model is resolved, never part of an index name. Unnamed indexes are named `ix_<table>_<column>` / `ux_<table>_<column>` rather than gorm's `idx_<table>_<column>`, but on a database gorm created that makes no difference: `AutoMigrate` matches existing indexes by definition (columns, order, uniqueness, predicate), not by name, so it adopts gorm's indexes — including the index behind a gorm `unique` constraint — instead of adding duplicates. A gorm index the model doesn't match, such as per-column unique indexes where the model now declares one composite unique index, is listed in `orm.Diff`'s `RemovedIndexes` and offered by `orm.GenerateMigration` as a commented `DROP INDEX`.
- **A unique index on a soft-delete model is partial.** With a `soft_delete` column, `unique` / `uniqueIndex` build a unique index over live rows only (`... WHERE deleted_at IS NULL`; a functional index on MySQL), so a soft-deleted row releases its value for reuse. gorm's unique index is full: a soft-deleted row keeps its value forever. (On MariaDB and MySQL before 8.0.13, which have neither partial nor functional indexes, it stays a full unique index, as in gorm: a soft-deleted row's value can't be reused.) On a database gorm created, `AutoMigrate` keeps gorm's full index (it never drops one) and doesn't add the partial one, so the old behaviour holds until you converge it — `orm.GenerateMigration` emits the SQL, which for a `uniqueIndex` is `DROP INDEX idx_<table>_<column>;` followed by the partial `CREATE UNIQUE INDEX` (dropping the index alone is enough: the next `AutoMigrate` creates the partial one). A gorm `unique` is a table constraint (`uni_<table>_<column>`), dropped with `ALTER TABLE <table> DROP CONSTRAINT uni_<table>_<column>` on Postgres and SQL Server or `DROP INDEX` on MySQL; on SQLite it needs a table rebuild.
- **The soft-delete column is indexed.** `soft_delete` implies a plain index on its column, since every default read filters on it — the equivalent of the `index` on `gorm.Model`'s `DeletedAt`. gorm's existing `idx_<table>_deleted_at` is adopted rather than duplicated, so no SQL is needed on an upgraded database; a soft-delete table without such an index gets one on the next `AutoMigrate` (an index build at startup — see [soft delete](soft-delete.md#the-soft-delete-column-is-indexed)).
- **An unexported embedded struct is flattened.** An anonymous embed of an unexported struct type (`type base struct{ ID int64 }` embedded as `base`) contributes its exported fields as columns, the way Go promotes them; gorm leaves such an embed out. Tag it `gorm:"-"` to leave it out here too.
- **Normalized errors.** Constraint and not-found errors map to portable sentinels (`liteorm.ErrUniqueViolation`, `ErrNoRows` — which *is* `sql.ErrNoRows`); test with `errors.Is` or the [`Is…` helpers](errors.md).

### Transactions

`liteorm.Transaction(ctx, db, fn)` is the closure helper, like gorm's `db.Transaction` — it commits when `fn` returns nil, rolls back on an error or panic. `liteorm.TransactionRetry` adds something gorm's helper doesn't: automatic retry of the whole closure on a normalized serialization, deadlock or lock-timeout failure. You can still drive a transaction directly (a nested `Begin` is a savepoint) when you want manual control:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
	return orm.NewRepo[User](tx).Create(ctx, &u)
})
```

See [Transactions](transactions.md).

## Names: opening a gorm database

gorm and LiteORM's native naming agree on most names (`UserID` → `user_id`, `CreatedAt` → `created_at`) but split runs of capitals differently: gorm writes `TLSMode` as `tls_mode`, `APIKey` as `api_key` and `HAProxyHTTPSRule` as `ha_proxy_http_s_rule`, where native naming writes `tlsmode`, `apikey` and `haproxy_httpsrule`. These rules keep an existing gorm database readable:

- **A field with a gorm tag keeps gorm's column name.** A field that carries a `gorm:"..."` tag without `column:` is named exactly as gorm names it (``TLSMode string `gorm:"not null"` `` → `tls_mode`) under either naming strategy, also when you add an `orm` tag that names no column (`orm:",notnull"`). The rule is per field, not per model: in the same struct, an untagged `APIKey string` is still named by the active strategy (`apikey` under the default).
- **Untagged fields of a model you carry over unchanged need `orm.UseNamingStrategy(orm.GormNaming)` or explicit names.** `GormNaming` reproduces gorm's default naming for every field of every model, including gorm's plural table names (`ALBSnippet` → `alb_snippets`, `Person` → `people`, `Status` → `statuses`). Call it once at startup, before any model is used. Otherwise, give each untagged field whose gorm name differs an explicit name (`orm:"api_key"`), and give each model a `TableName()`, since table names stay native. `orm.UsePluralTableNames(true)` is not a substitute: it pluralizes the native snake_case (`albsnippets`), which isn't gorm's name. The [porter](#the-automated-path) writes all of these names out for the types in the source you port; a type declared elsewhere is reported, not handled.
- **Relation keys accept either naming.** gorm names an inferred key as the field `<Type>ID` would be named (`GPU` → `gp_uid`, `ALBSnippet` → `alb_snippet_id`). Under the default strategy LiteORM also accepts the native name (`gpu_id`, `albsnippet_id`), uses whichever one the key-holding model has, and returns an error naming both when it has neither or both. Under `GormNaming` only gorm's name is used.
- **`AutoMigrate` refuses to add a duplicate under the other naming.** If a model resolves a field to `apikey` while the table has `api_key`, or the reverse, it returns an error naming the field and both columns, and runs no DDL on that table. This is what catches an untagged field you forgot: a strategy that doesn't match the database fails loudly instead of adding an empty column that hides your data. Fix it by naming the column (`orm:"api_key"`) or switching strategy. A live column another field of the model already maps to doesn't count.

```go
orm.UseNamingStrategy(orm.GormNaming) // once, before any model is used

type ALBSnippet struct { // table alb_snippets
	ID      uint
	TLSMode string // column tls_mode
}
```

## The automated path

You don't have to rewrite tags by hand. The codegen porter rewrites `gorm:"..."` struct tags into native `orm:"..."` tags and fixes the `gorm.DeletedAt` field, so a gorm codebase can drop the `gorm.io/gorm` dependency and read as idiomatic LiteORM:

```go
import "liteorm.org/gen"

out, notes, err := gen.PortSource(src) // src is Go source bytes; out is the rewritten file

outs, notes, err := gen.PortPackage(files) // a package's files ported together: name -> source
```

The porter only sees the source you give it, so port a package's model files together with `PortPackage`: a base struct (`type Base struct{ ID uint ... }`) usually lives in its own file, and the structs embedding it are only recognized as models when the porter can see it. A type it can't see, such as one from another package, is reported in the notes.

A ported model has no gorm tags left (apart from a field that keeps its gorm tag, described below, which keeps gorm's column name), so it is named with LiteORM's default naming. The porter therefore writes gorm's names out wherever they differ from that default: every rewritten tag starts with gorm's column name (`TLSMode` with `gorm:"not null"` → `orm:"tls_mode,notnull"`), an untagged field gains one when needed (`APIKey` → `orm:"api_key"`), a relation gains `fk:` when gorm's key differs from the one LiteORM would infer, and a model gains a `TableName()` returning gorm's table (`ALBSnippet` → `"alb_snippets"`) unless it declares one or inherits one through an anonymous embed, which gorm used too. A struct that embeds a model-like base anonymously (`type APIUser struct{ Base; APIKey string }` with the `ID` in `Base`) is a model too. The embedded base itself gets gorm's column names but no `TableName()`, because the structs embedding it would inherit the method; the porter adds a note instead. An embedded struct that is a table in its own right (a relation target) does get one when every struct embedding it has its own. A struct flattened through a named `embedded` field doesn't pass on methods, so it still gets a `TableName()` when it is also a table. A struct stored in one column through `serializer:` is not a table (the field holding it is a column, in either tag): it gets no `TableName()` and its untagged fields keep their names, but its gorm tags are rewritten like any other. The ported code works the same under either naming strategy.

`notes` flags anything to handle by hand: an embedded `gorm.Model` (also through a local alias such as `type M = gorm.Model`; a `gorm.DeletedAt` alias field is rewritten like the type itself, and the alias declaration is left for you to remove), dropped unsupported keys or index options, a field whose type is declared elsewhere and may be a column needing gorm's name, an anonymous embed of a type the porter can't see, each added `TableName()` (with a warning when structs outside the ported files would inherit it), each struct that keeps a `TableName()` inherited from an embedded type, a type declared in two of the ported files, and the files that need `goimports`. Index entries are rewritten to the native form — `index:idx_prio,priority:2` becomes `index:idx_prio:2`, `uniqueIndex:idx_a_b` becomes `uniqueindex:idx_a_b`. Read and write permissions keep gorm's meaning (`<-:false` and `->` → `readonly`, `->:false;<-` → `writeonly`, `->:false` alone → `readonly,writeonly`), the meaning the `orm` package gives the original gorm tag, and `-:migration` becomes `nomigrate`. A field keeps its `gorm` tag, with a note, when the `orm` tag can't carry a setting whose loss would build a different schema or change the writes: a `where:` index predicate, a value containing a comma such as `type:decimal(10,2)` or `default:'a,b'` (`orm` tag options are comma-separated), or a create-only or update-only write (`<-:create`, `<-:update`); the `orm` package reads it natively. The [codegen guide](codegen.md#the-gorm-porter) lists every form. Other index options the `orm` package doesn't support (`length:`, `type:`, `sort:desc`, `expression:`, a `class:` other than `UNIQUE`) are dropped with a note, as the `orm` package would reject them in either tag; declare such an index in a migration; a comma-bearing value on a field that must be ported for that reason is dropped with a note too. Apart from what the notes report, a ported model behaves as gorm treats the original; the port is about cleanliness and shedding the dependency. See the runnable [`examples/gormport`](../../examples/gormport/) and the [codegen guide](codegen.md).

## See also

- [ORM models](orm.md) · [Associations](associations.md) · [Soft delete](soft-delete.md) — the declarative front-end in depth.
- [Cheat sheet](../reference/cheatsheet.md) — the whole surface at a glance.
- [Recipes](recipes.md) — common tasks, copy-paste.
