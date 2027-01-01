# Composite keys

A composite primary key spans more than one column — a `(tenant_id, user_id)` membership, an `(order_id, line_no)` line item. In LiteORM you declare one by tagging several fields `pk`, and the [repository](crud.md) then addresses each row by its whole key. This guide covers declaring the key, keyed access with `Get(ctx, a, b)`, and how composite keys interact with associations, soft delete, and migrations.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Declaring a composite key

Tag every column that is part of the key with `pk`. The key spans them in declaration order, and — unlike a bare `int64 ID` — no part of it is auto-increment unless [you ask for it](#a-part-the-database-generates), because you assign each part yourself:

```go
type Membership struct {
	TenantID int64 `orm:"tenant_id,pk"`
	UserID   int64 `orm:"user_id,pk"`
	Role     string
}

func (Membership) TableName() string { return "memberships" }
```

`AutoMigrate` renders this as a table-level constraint — `PRIMARY KEY ("tenant_id", "user_id")` — with the member columns declared plainly (no inline `PRIMARY KEY`) on every backend. Compare this to a single-column key, where `AutoMigrate` renders the key inline on the column itself.

In the resolved [schema](https://pkg.go.dev/liteorm.org/orm#Schema), `Schema.PKs` is always the full, ordered list of key fields, while `Schema.PK` — the single-PK convenience — is `nil` for a composite key. Code that must work for both key shapes should read `PKs`.

## A part the database generates

Tag one integer part `autoincrement` (gorm's `autoIncrement` means the same) and the database generates it for a row that doesn't set it:

```go
type OrderLine struct {
	OrderID int64 `orm:"order_id,pk"`
	LineID  int64 `orm:"line_id,pk,autoincrement"`
	Note    string
}

line := OrderLine{OrderID: 7, Note: "gift"}
err := orm.NewRepo[OrderLine](sess).Create(ctx, &line) // line.LineID is the generated value
```

- A value that is set is stored as it is, on every backend and by both front-ends. One batch may hold rows of both kinds. The other single-key option for this, `omitzero`, isn't needed.
- The numbers count up over the whole table: they don't start again at 1 for each order.
- **SQLite can't generate a part of a key.** There an insert whose field isn't set is an error that names the field, and nothing is stored. Set the value yourself, or use a single-column key.
- Two parts may be tagged `autoincrement`. Only Postgres makes a table with two such columns; MySQL, MariaDB and SQL Server refuse it.
- MySQL and MariaDB want such a column first in an index. When it isn't the first part of the key, `AutoMigrate` creates the table with an index on it, and `Diff` doesn't report that index.
- On MySQL and MariaDB, which don't return the rows they write, a batch takes one `INSERT` for each row without a value.
- `AutoMigrate` doesn't change a column of an existing table, and `Diff` doesn't compare how its values are generated. On a table without the generator an insert that leaves the value out is an error. An insert that sets the value works there too. Add the generator [yourself](#composite-keys-and-migrations).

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
| `GetMany(ctx, keys...)` | no — single-column PK only |
| `FindInBatches(ctx, n, fn)` | no — keyset chunks need one key column |

For a composite-key model, reach these batch shapes with an explicit [`query.Select`](query.md) on the same session instead.

## Composite keys and associations

Relations join on a **single** column on each side, so none can join on a whole composite key. LiteORM never picks a part of one by itself:

- A has-many, has-one, many-to-many or polymorphic relation field on a composite-key model is a schema error, and so is a many-to-many or a belongs-to whose target has a composite key: resolving the model fails with an error naming the field, and every orm call on the model returns that error. That holds for `gorm` tags too, where gorm would join `foreignKey:UserID` on the column `id` alone. Keep such a field out of the schema with `orm:"-"`, and fetch the related rows with an explicit [`query.Select`](query.md) on the same session.
- **Name the column, and the relation joins on it:** `references:<col>` (in a many-to-many `fk:<col>` for the owner's and `references:<col>` for the target's). Any column will do, also one that isn't part of the key. Name one that identifies the row on its own, such as a unique `email`, or an `id` that is never the same for two tenants. Where two rows share the value, both are taken for the same owner: both get all the related rows, a belongs-to loads either of them, and `AssociationOf` counts and changes the rows of both.
- The related model may have a composite key, as the lines of an order do. `Load`, `Preload`, `CreateWithRelations` and `AssociationOf(...).Count` work on them. `Attach`, `Detach` and `Replace` of a has-many or has-one are an error, because they address the rows by a single key: set the foreign key and `Update` the row. `Clear` is refused by the database when the foreign key is a part of the key, which can't be NULL.
- A belongs-to **from** a composite-key model works: keep the pointing column single (e.g. `TenantID` referencing `Tenant.ID`) and let it drive the relation. A composite key doesn't block ordinary single-column foreign keys on the struct.
- A [foreign key constraint](indexes-constraints.md#foreign-keys-are-opt-in) to one part of a composite key is an error, unless that column has a unique index of its own.

See [associations](associations.md) for how `orm.Load` and the `orm.AssociationOf` handle work.

## Composite keys and soft delete

Soft delete is orthogonal to the key shape. Add the `sql.NullTime` field tagged `softdelete` and `Delete` soft-deletes, reads exclude deleted rows by default, and `IncludeDeleted()` / `OnlyDeleted()` / `ForceDelete` give the opt-outs — all keyed by the full composite key:

```go
type Membership struct {
	TenantID  int64        `orm:"tenant_id,pk"`
	UserID    int64        `orm:"user_id,pk"`
	Role      string
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}
```

One interaction is worth knowing: the [partial unique index](soft-delete.md) that frees a unique value on soft delete is built for `unique`-tagged **columns**, not for the primary key. The primary key stays a full constraint, so a soft-deleted `(tenant, user)` row still occupies that key pair. If you need to re-add a soft-deleted membership, `Restore` it rather than `Create` a duplicate — see [soft delete](soft-delete.md).

## Composite keys and migrations

`AutoMigrate` creates the composite key as a table-level `PRIMARY KEY (...)` when it first creates the table. The primary key is fixed at creation: like every constraint change, altering a table's key afterward is destructive and is handled through a [reviewable migration](migrations.md), never applied silently. So decide the key when you first model the table.

To have the database generate a column of a table that exists, give it the generator in a migration, starting above the values it has:

| Backend | Statements |
| --- | --- |
| Postgres | `CREATE SEQUENCE order_line_line_id_seq OWNED BY order_line.line_id;` then `SELECT setval('order_line_line_id_seq', (SELECT COALESCE(MAX(line_id), 0) + 1 FROM order_line), false);` and `ALTER TABLE order_line ALTER COLUMN line_id SET DEFAULT nextval('order_line_line_id_seq');` |
| MySQL, MariaDB | ``ALTER TABLE order_line ADD INDEX (line_id), MODIFY line_id BIGINT NOT NULL AUTO_INCREMENT;`` (no index if it is the first column of the key). A row with the value 0 gets a new one, unless the session has the SQL mode `NO_AUTO_VALUE_ON_ZERO` |
| SQL Server | A column can't become an `IDENTITY`: create a new table, copy the rows with `SET IDENTITY_INSERT` on, and rename it |

## See also

- [Indexes & constraints](indexes-constraints.md) — the `pk` tag alongside unique/index/check.
- [CRUD with the Repo](crud.md) — `Get`/`Update`/`Delete` and the batch helpers.
- [Soft delete](soft-delete.md) — the partial unique index and `Restore`.
- [Migrations](migrations.md) — how the key is emitted and why it's create-time.
- [Associations](associations.md) — the relations a composite-key model can and can't declare.
