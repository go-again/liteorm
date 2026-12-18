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

## Step 2 — rewrite to native tags (optional, drops gorm dep)

`gen.PortSource` rewrites `gorm:"..."` → `orm:"..."` on Go source, and `gorm.DeletedAt` → `sql.NullTime` + a `soft_delete` tag.

```go
out, notes, err := gen.PortSource(src /* []byte of the model file */)
// out = rewritten source; notes = dropped/unsupported tag keys + import hints
```

Then `goimports -w` the result: `gorm.io/gorm` becomes unused and `database/sql` is now required. The porter only edits tag literals and the one field type; all other formatting is preserved.

Tag translation (a sample):

| gorm | orm |
| --- | --- |
| `primaryKey` | `pk` |
| `column:x` | `x` (the column name) |
| `unique` / `uniqueIndex` (unnamed) | `unique` |
| `uniqueIndex:n` / `uniqueIndex:n,priority:p` | `uniqueindex:n` / `uniqueindex:n:p` |
| `index:n` / `index:n,priority:p` | `index:n` / `index:n:p` |
| `where:` index predicate (the field's only unportable index option) | the field keeps its gorm tag (read natively), with a note |
| other index options (`length:`, `type:`, `sort:desc`, `expression:`, `class:` other than `UNIQUE`) | dropped with a note — orm rejects them in either tag; declare that index in a migration |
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
| Pluralized table names by default | Opt-in: `orm.UsePluralTableNames(true)` restores gorm-style plurals globally (`orm.RegisterPlural` for irregulars). Otherwise `snake_case(TypeName)` singular, or pin with `TableName()`. |
| Shared `index:<name>` / `uniqueIndex:<name>` = one composite index | Same: one composite index, ordered by `priority:` then field order. Unsupported index sub-options are a schema error, never part of the name. |
| Index names `idx_<table>_<col>` | `ix_`/`ux_<table>_<col>`, but `AutoMigrate` matches live indexes by definition (columns, order, uniqueness, predicate), so gorm's indexes — and the index behind a gorm `unique` constraint — are adopted, not duplicated. |
| `uniqueIndex` / `unique` is a full unique index; a soft-deleted row keeps its value | On a `soft_delete` model it is partial (`WHERE deleted_at IS NULL`; functional on MySQL 8.0.13+), so a soft-deleted value is reusable — except on MariaDB / older MySQL, where it is a plain full unique index, as in gorm, and a soft-deleted row's value can't be reused. An upgraded gorm database keeps gorm's full index until converged — `orm.Diff` reports it in `ChangedIndexes`; `orm.GenerateMigration` emits the SQL. For a `uniqueIndex`: `DROP INDEX idx_<t>_<c>;` (the next `AutoMigrate` creates the partial one). For a `unique` constraint: `ALTER TABLE <t> DROP CONSTRAINT uni_<t>_<c>` (Postgres/SQL Server), `DROP INDEX uni_<t>_<c> ON <t>` (MySQL), table rebuild (SQLite). |
| `gorm.Model`'s `DeletedAt` carries `index` | `soft_delete` implies the same index; gorm's `idx_<t>_deleted_at` is adopted. A soft-delete table without one gets it on the next `AutoMigrate` (an index build at startup on large tables). |
| Hooks as methods (silent if mis-signed) | Hooks are typed on T — a wrong signature is a compile error (see orm-models skill). |

## Pitfalls

- `gorm.Model`'s embedded `ID uint` becomes `int64` in liteorm conventions — the porter reports the suggested explicit fields rather than guessing the embed.
- After porting, accessing a relation field without `orm.Load` returns zero — there is no lazy fetch to fall back on.
- Don't forget the `database/sql` import for the rewritten `sql.NullTime` field.
- After the first `AutoMigrate` on an upgraded gorm database, run `orm.Diff` once: `ChangedIndexes` lists the gorm unique indexes that still differ from a fresh LiteORM database (full vs partial under soft delete), and `RemovedIndexes` the gorm indexes no model index matches (e.g. per-column uniques replaced by a composite one). Converge them with `orm.GenerateMigration`, or upgraded and fresh databases will disagree on whether a soft-deleted value can be reused.

## Deeper

- See the orm-models and codegen skills.
- API: https://pkg.go.dev/liteorm.org/orm and https://pkg.go.dev/liteorm.org/gen
