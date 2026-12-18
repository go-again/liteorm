---
name: porting-from-gorm
description: Use when migrating a gorm codebase to liteorm — running models on gorm tags as-is, rewriting them to native orm tags, and adjusting for what differs.
---

# Porting from gorm

liteorm's `orm` front-end reads `gorm:"..."` struct tags natively, so most gorm models run unchanged. Rewriting to native `orm:"..."` tags is optional cleanup that drops the gorm dependency. The behavioral differences (explicit loading, soft-delete scopes) are the part that needs attention.

## Step 1 — it probably already works

Point the orm Repo at your existing gorm-tagged struct:

```go
type User struct {
    ID    uint   `gorm:"primaryKey"`
    Email string `gorm:"column:email;uniqueIndex;not null"`
}
func (User) TableName() string { return "users" }

_ = orm.AutoMigrate[User](ctx, db)
_ = orm.NewRepo[User](db).Create(ctx, &u)
```

A ported model and the original behave identically; gorm tags are translated by the same resolver.

**Names.** A gorm-tagged model (any field, own or embedded, has a `gorm:` tag) names every column without an explicit name, and every inferred relation key, exactly as gorm: `TLSMode` → `tls_mode`, `APIKey` → `api_key`, belongs-to `ALBSnippet` → `alb_snippet_id`. That holds under either naming strategy. Untagged models use liteorm's native naming (`tlsmode`, `apikey`) unless you switch:

```go
orm.UseNamingStrategy(orm.GormNaming) // once at startup, before any model is used
```

`GormNaming` reproduces gorm's default `NamingStrategy` for every model: columns, and gorm's plural table names (`ALBSnippet` → `alb_snippets`, `HAProxyHTTPSRule` → `ha_proxy_http_s_rules`, `Person` → `people`). Under the default `NativeNaming`, table names stay singular native snake_case: give each model a `TableName()` (as above) — table names do not follow gorm tags. `orm.UsePluralTableNames(true)` is not gorm-exact (`albsnippets`).

**Safety net.** If a model resolves a field to one naming (`tlsmode`) while the live table has the other (`tls_mode`), `AutoMigrate` returns an error naming the field and both columns and runs no DDL on that table; `GenerateMigration` emits it as a `-- naming collision` comment. Fix by naming the column (`orm:"tls_mode"`) or switching strategy — never by letting it add the column.

## Step 2 — rewrite to native tags (optional, drops gorm dep)

`gen.PortSource` rewrites `gorm:"..."` → `orm:"..."` on Go source, and `gorm.DeletedAt` → `sql.NullTime` + a `soft_delete` tag.

```go
out, notes, err := gen.PortSource(src /* []byte of the model file */)
// out = rewritten source; notes = dropped/unsupported tag keys + import hints
```

Then `goimports -w` the result: `gorm.io/gorm` becomes unused and `database/sql` is now required. The porter only edits tag literals and the one field type, and adds `TableName()` methods; all other formatting is preserved.

The output keeps gorm's names (the ported model has no gorm tags, so it would otherwise get native names): rewritten tags start with gorm's column (`TLSMode` + `gorm:"not null"` → `orm:"tls_mode,notnull"`), untagged column fields gain `orm:"<gorm column>"` where it differs (`APIKey` → `orm:"api_key"`), relations gain `fk:<gorm key>` where liteorm would infer another, and each model gains `func (T) TableName() string` returning gorm's table (`ALBSnippet` → `"alb_snippets"`) unless the file has one. Untagged fields whose types are declared elsewhere are listed in `notes` with their gorm column instead.

Tag translation (a sample):

| gorm | orm |
| --- | --- |
| `primaryKey` | `pk` |
| `column:x` | `x` (the column name, always the first token) |
| (no `column:`) | gorm's column name, e.g. `tls_mode` for `TLSMode` |
| `uniqueIndex` / `unique` | `unique` |
| `not null` | `notnull` |
| `default:v` / `size:n` / `type:t` / `check:e` | `default:v` / `size:n` / `type:t` / `check:e` |
| `autoCreateTime` / `autoUpdateTime` | `autocreatetime` / `autoupdatetime` |
| `many2many:t` | `m2m:t` |
| `foreignKey:c` / `references:c` | `fk:c` / `references:c` |
| `gorm.Model` embed | reported with suggested explicit fields (ID + timestamps + soft-delete) |
| `gorm.DeletedAt` | `sql.NullTime` + `soft_delete` |

## Step 3 — adjust for what differs

| gorm | liteorm |
| --- | --- |
| Lazy association loading | None. Call `orm.Load[P,C](ctx, sess, parents, "Field")` explicitly — it's N+1-safe (one query per call). |
| `Preload("A").Preload("B")` | Separate `orm.Load` calls; for a nested path use `orm.LoadPath(ctx, sess, roots, "A.B")` (or `Preloader.With("A.B")`) — one batched query per segment. |
| Soft delete hidden automatically + `Unscoped()` | Default reads also hide deleted rows, but the opt-outs are explicit: `IncludeDeleted()` / `OnlyDeleted()` / `ForceDelete`. |
| `gorm.DeletedAt` field type | `sql.NullTime` with the `soft_delete` tag. |
| Pluralized table names by default | Opt-in: `orm.UseNamingStrategy(orm.GormNaming)` gives gorm's exact table and column names globally. Otherwise `snake_case(TypeName)` singular, or pin with `TableName()`. (`orm.UsePluralTableNames(true)` pluralizes native snake_case — not gorm-exact for acronyms.) |
| Every tag token is an option (`primaryKey;autoIncrement`) | In `orm:"..."` the first token is the column name: `orm:"id,pk,autoincrement"` or `orm:",pk,autoincrement"`. `orm:"pk,autoincrement"` / `orm:"type:text"` fail with a did-you-mean error before any DDL. A column named like an option: `orm:"column:index"`. |
| Hooks as methods (silent if mis-signed) | Hooks are typed on T — a wrong signature is a compile error (see orm-models skill). |

## Pitfalls

- `gorm.Model`'s embedded `ID uint` becomes `int64` in liteorm conventions — the porter reports the suggested explicit fields rather than guessing the embed.
- After porting, accessing a relation field without `orm.Load` returns zero — there is no lazy fetch to fall back on.
- Don't forget the `database/sql` import for the rewritten `sql.NullTime` field.
- Hand-writing `orm:"pk"` (gorm habit) is an error, not a column named `pk` — put the column name (or nothing) first: `orm:",pk"`.
- Under the default strategy, a gorm model with no gorm tags at all (`type Tag struct{ ID uint; APIKey string }`) is named natively (`apikey`, not gorm's `api_key`). Use `GormNaming`, tag the column, or run the porter; otherwise `AutoMigrate` against gorm's table errors rather than adding the column.

## Deeper

- See the orm-models and codegen skills.
- API: https://pkg.go.dev/liteorm.org/orm and https://pkg.go.dev/liteorm.org/gen
