# Composite keys

A composite primary key spans more than one column — a `(tenant_id, user_id)` membership, an `(order_id, line_no)` line item. In LiteORM you declare one by tagging several fields `pk`, and the [repository](crud.md) then addresses each row by its whole key. This guide covers declaring the key, keyed access with `Get(ctx, a, b)`, and how composite keys interact with associations, soft delete, and migrations.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Declaring a composite key

Tag every column that is part of the key with `pk`. The key spans them in declaration order, and — unlike a bare `int64 ID` — a composite key is never auto-increment, because you assign each part yourself:

```go
type Membership struct {
	TenantID int64 `orm:"tenant_id,pk"`
	UserID   int64 `orm:"user_id,pk"`
	Role     string
}

func (Membership) TableName() string { return "memberships" }
```

`AutoMigrate` renders this as a table-level constraint — `PRIMARY KEY ("tenant_id", "user_id")` — with the member columns declared plainly (no inline `PRIMARY KEY`, no `AUTOINCREMENT`) on every backend. Compare this to a single-column key, where `AutoMigrate` renders the key inline on the column itself.

In the resolved [schema](https://pkg.go.dev/liteorm.org/orm#Schema), `Schema.PKs` is always the full, ordered list of key fields, while `Schema.PK` — the single-PK convenience — is `nil` for a composite key. Code that must work for both key shapes should read `PKs`.

## Keyed access: Get(ctx, a, b)

`Repo.Get` takes one value per key column, in declaration order:

```go
repo := orm.NewRepo[Membership](sess)

m, err := repo.Get(ctx, tenantID, userID) // WHERE tenant_id = ? AND user_id = ?
```

The count is checked: passing the wrong number of key values is a hard error, not a silent partial match. `Update` and `Delete` are keyed the same way — they build a `WHERE` clause over every key column from the value you pass, so they target exactly one row:

```go
m.Role = "admin"
err = repo.Update(ctx, &m) // WHERE tenant_id = ? AND user_id = ?
err = repo.Delete(ctx, &m) // same key match
```

`Create`, `Save`, `Find`, and the read finishers (`First`/`Count`/`Exists`) all work unchanged on a composite-key model. `Save` with every key part set updates the row with that key, and inserts it when no such row exists yet; with any part still zero it inserts.

### What needs a single-column key

A few batch helpers key rows through a `WHERE pk IN (...)` clause, which a composite key can't express, so they require a single-column key and return a clear error otherwise:

| Method | Composite key? |
| --- | --- |
| `Get(ctx, a, b)` | yes — one value per column |
| `Update` / `Delete` | yes |
| `Save` | yes — inserts a key that has no row yet |
| `GetByKeys(ctx, keys...)` | no — single-column PK only |
| `FindInBatches(ctx, n, fn)` | no — keyset chunks need one key column |

For a composite-key model, reach these batch shapes with an explicit [`query.Select`](query.md) on the same session instead.

## Composite keys and associations

Relations join on a **single** key column, so a composite key can't be the owner side of a relation:

- A has-many, has-one, many-to-many, or polymorphic relation field on a composite-key model is a schema error: resolving the model fails with an error naming the field, and every orm call on the model returns that error. Keep such a field out of the schema with `orm:"-"`, and fetch the related rows with an explicit [`query.Select`](query.md) on the same session.
- A many-to-many whose target has a composite key is an error for the same reason, and so is a belongs-to pointing at a composite-key target unless `references:` names a single target column.
- A belongs-to **from** a composite-key model works: keep the pointing column single (e.g. `TenantID` referencing `Tenant.ID`) and let it drive the relation. A composite key doesn't block ordinary single-column foreign keys on the struct.

See [associations](associations.md) for how `orm.Load` and the `orm.Assoc` handle work.

## Composite keys and soft delete

Soft delete is orthogonal to the key shape. Add the `sql.NullTime` field tagged `soft_delete` and `Delete` soft-deletes, reads exclude deleted rows by default, and `IncludeDeleted()` / `OnlyDeleted()` / `ForceDelete` give the opt-outs — all keyed by the full composite key:

```go
type Membership struct {
	TenantID  int64        `orm:"tenant_id,pk"`
	UserID    int64        `orm:"user_id,pk"`
	Role      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}
```

One interaction is worth knowing: the [partial unique index](soft-delete.md) that frees a unique value on soft delete is built for `unique`-tagged **columns**, not for the primary key. The primary key stays a full constraint, so a soft-deleted `(tenant, user)` row still occupies that key pair. If you need to re-add a soft-deleted membership, `Restore` it rather than `Create` a duplicate — see [soft delete](soft-delete.md).

## Composite keys and migrations

`AutoMigrate` creates the composite key as a table-level `PRIMARY KEY (...)` when it first creates the table. The primary key is fixed at creation: like every constraint change, altering a table's key afterward is destructive and is handled through a [reviewable migration](migrations.md), never applied silently. So decide the key when you first model the table.

## See also

- [Indexes & constraints](indexes-constraints.md) — the `pk` tag alongside unique/index/check.
- [CRUD with the Repo](crud.md) — `Get`/`Update`/`Delete` and the batch helpers.
- [Soft delete](soft-delete.md) — the partial unique index and `Restore`.
- [Migrations](migrations.md) — how the key is emitted and why it's create-time.
- [Associations](associations.md) — the relations a composite-key model can and can't declare.
