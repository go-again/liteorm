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

- **Table names are singular by default.** Out of the box `User` maps to table `user`, not `users`. To open a database gorm created, either switch to gorm's names with `orm.UseNamingStrategy(orm.GormNaming)` or pin each table with `func (User) TableName() string { return "users" }` — see [names: opening a gorm database](#names-opening-a-gorm-database).
- **`gorm:"..."` tags are read as-is.** A ported model behaves identically, column names included; you don't have to convert tags to `orm:"..."`. The one type change: a `gorm.DeletedAt` field becomes a `sql.NullTime` tagged `soft_delete` — the porter below does this for you.
- **In an `orm:"..."` tag the first token is the column name.** gorm's `gorm:"primaryKey;autoIncrement"` is all options; the `orm` equivalent is `orm:"id,pk,autoincrement"` (or `orm:",pk,autoincrement"` to keep the default name). A tag that starts with an option, such as `orm:"pk,autoincrement"` or `orm:"type:text"`, is rejected with a did-you-mean error before any SQL runs. For a column genuinely named like an option, write `orm:"column:index"` — see [the tag grammar](declaring-models.md#the-tag-grammar).
- **Eager loading is explicit and N+1-safe.** There's no lazy loading; you call `orm.Load`/`LoadPath` for exactly the relations you want, and each is one batched query (the test suite asserts the query count). Touching an unloaded relation field gives the zero value, never a hidden query.
- **Keyed `Update`/`Delete` return `ErrNoRows` on no match.** Updating a missing or out-of-scope (soft-deleted) row is `liteorm.ErrNoRows`, not a silent success — so a no-op is something you can detect. (gorm reports `RowsAffected` instead.) Reach a soft-deleted row on purpose with `IncludeDeleted()`.
- **No cascade saves.** A write persists one model; you save associations explicitly (create the rows, then wire them with `orm.Assoc`). This keeps writes predictable and bulk-load-friendly.
- **Context first.** `ctx` is the first argument everywhere, instead of `db.WithContext(ctx)`.
- **Two front-ends.** For anything beyond CRUD — joins, unions, window functions, CTEs — drop to the explicit [`query`](query.md) builder on the *same* `Session`/transaction, rather than bending the ORM. A value fetched one way feeds the other.
- **Normalized errors.** Constraint and not-found errors map to portable sentinels (`liteorm.ErrUniqueViolation`, `ErrNoRows` — which *is* `sql.ErrNoRows`); test with `errors.Is` or the [`Is…` helpers](errors.md).

### Transactions

`liteorm.Transaction(ctx, db, fn)` is the closure helper, like gorm's `db.Transaction` — it commits when `fn` returns nil, rolls back on an error or panic. `liteorm.TransactionRetry` adds something gorm's helper doesn't: automatic retry of the whole closure on a normalized serialization/deadlock failure. You can still drive a transaction directly (a nested `Begin` is a savepoint) when you want manual control:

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

A ported model has no gorm tags left, so it is named with LiteORM's default naming. The porter therefore writes gorm's names out wherever they differ from that default: every rewritten tag starts with gorm's column name (`TLSMode` with `gorm:"not null"` → `orm:"tls_mode,notnull"`), an untagged field gains one when needed (`APIKey` → `orm:"api_key"`), a relation gains `fk:` when gorm's key differs from the one LiteORM would infer, and a model gains a `TableName()` returning gorm's table (`ALBSnippet` → `"alb_snippets"`) unless it declares one or inherits one through an anonymous embed, which gorm used too. A struct that embeds a model-like base anonymously (`type APIUser struct{ Base; APIKey string }` with the `ID` in `Base`) is a model too. The embedded base itself gets gorm's column names but no `TableName()`, because the structs embedding it would inherit the method; the porter adds a note instead. An embedded struct that is a table in its own right (a relation target) does get one when every struct embedding it has its own. A struct flattened through a named `embedded` field doesn't pass on methods, so it still gets a `TableName()` when it is also a table. A struct stored in one column through `serializer:` is not a table: it gets no `TableName()` and its untagged fields keep their names, but its gorm tags are rewritten like any other. The ported code works the same under either naming strategy.

`notes` flags anything to handle by hand: an embedded `gorm.Model`, dropped unsupported keys, a field whose type is declared elsewhere and may be a column needing gorm's name, an anonymous embed of a type the porter can't see, each added `TableName()` (with a warning when structs outside the ported files would inherit it), each struct that keeps a `TableName()` inherited from an embedded type, a type declared in two of the ported files, and the files that need `goimports`. Because the `orm` package reads gorm tags natively, the port is about cleanliness and shedding the dependency — not correctness. See the runnable [`examples/gormport`](../../examples/gormport/) and the [codegen guide](codegen.md).

## See also

- [ORM models](orm.md) · [Associations](associations.md) · [Soft delete](soft-delete.md) — the declarative front-end in depth.
- [Cheat sheet](../reference/cheatsheet.md) — the whole surface at a glance.
- [Recipes](recipes.md) — common tasks, copy-paste.
