# Indexes & constraints

Indexes and constraints are declared on your model with struct tags, and [`AutoMigrate`](migrations.md) turns them into DDL when it creates the table. This guide covers the `unique`, `index`, `notnull`, `check`, and foreign-key tags, composite indexes, the partial unique index that keeps [soft delete](soft-delete.md) honest, how an existing database's indexes are recognised, and opt-in foreign-key enforcement.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## The tags at a glance

Every constraint below is a column tag — an option in the comma-separated `orm:"..."` form (or the semicolon-separated `gorm:"..."` form, read natively). A bare `int64 ID` field is the auto-increment primary key by convention, so you rarely tag it.

| I want… | Tag |
| --- | --- |
| a unique column | `unique` |
| a non-unique secondary index | `index` (or `index:name` to name it) |
| a composite index | the same `index:name` on each field (`uniqueindex:name` for a unique one) |
| a `NOT NULL` column | `notnull` |
| a `CHECK` constraint | `check:EXPR` |
| a `DEFAULT` value | `default:VALUE` |
| this belongs-to relation's FK enforced | `constraint:fk` on the relation field |

```go
type User struct {
	ID    int64
	Email string `orm:"email,unique,notnull"`
	Name  string `orm:"name,index"`
	Age   int    `orm:"age,check:age >= 0"`
	Plan  string `orm:"plan,default:free"`
}

func (User) TableName() string { return "users" }
```

`notnull` renders `NOT NULL` on the column, `default:` renders `DEFAULT` (a string default is quoted as a SQL literal, matching gorm; wrap a SQL expression in parentheses to pass it through verbatim), and `check:` renders an inline `CHECK (expr)`. Because the native `orm` tag is comma-separated, a `check:` or `default:` expression that itself contains a comma is truncated — use the semicolon-separated `gorm` tag for those:

```go
Age int `gorm:"column:age;check:age BETWEEN 0 AND 150"`
```

## Unique columns

`unique` emits a `CREATE UNIQUE INDEX` named `ux_<table>_<column>`, run right after the `CREATE TABLE`:

```go
Slug string `orm:"slug,unique"`
// → CREATE UNIQUE INDEX "ux_posts_slug" ON "posts" ("slug")
```

`uniqueindex:name` does the same under the name you give; in the gorm tag that is `uniqueIndex:name`. A named unique index keeps its name, and when several fields share it they form one composite unique index (see [composite indexes](#composite-indexes)) — never one stricter single-column index per field.

A violation surfaces as a normalized `liteorm.ErrUniqueViolation` regardless of backend — see [errors](errors.md).

### Unique columns on soft-delete models

When the model has a [soft-delete](soft-delete.md) column, a soft-deleted row would normally keep occupying its unique value, so you could never reuse a slug or email that belonged to a deleted record. `AutoMigrate` avoids this by building the unique index as a *partial* index scoped to live rows:

- SQLite, Postgres, and SQL Server get a filtered index: `... ("slug") WHERE "deleted_at" IS NULL`.
- MySQL, which has no partial index, gets an equivalent functional index that returns `NULL` (and so drops out of the uniqueness check) for soft-deleted rows.

The effect is identical everywhere: once a row is soft-deleted its unique value is released, and a new live row can take it. You get this automatically for any soft-delete model you migrate, and it applies to composite unique indexes too. See [soft delete](soft-delete.md) for the full behavior.

### The soft-delete column is indexed

Every default read of a soft-delete model filters on the soft-delete column, so the model's index set includes a plain index on it, `ix_<table>_<column>` — unless a field already declares a single-column index on that column (a gorm `DeletedAt` tagged `index`, for instance). Because existing indexes are [matched by definition](#existing-indexes-are-matched-by-definition), a database that already has an equivalent index under another name, such as `idx_<table>_deleted_at`, gets no second one.

## Secondary indexes

`index` emits a plain `CREATE INDEX` named `ix_<table>_<column>`, or the name you give with `index:name`:

```go
type Event struct {
	ID        int64
	UserID    int64     `orm:"user_id,index"`               // → ix_events_user_id
	Kind      string    `orm:"kind,index:idx_event_kind"`   // → idx_event_kind
	CreatedAt time.Time `orm:"created_at,index"`
}
```

A column tagged both `unique` and `index` gets only the unique index, which already serves lookups.

## Composite indexes

Fields that name the same index form **one** composite index over all of them. Columns are ordered by priority (lowest first), and fields with equal priority keep their declaration order; a field without a priority has priority 10, so it sorts after any field given a lower one.

The native tag attaches the priority to the name with a colon — `index:<name>:<priority>` or `uniqueindex:<name>:<priority>` — because the `orm` tag is comma-separated and a separate option couldn't say which index it belongs to. The gorm tag uses gorm's own sub-option syntax, `index:<name>,priority:<n>`:

```go
type ConfigVersion struct {
	ID       int64
	FileType string `orm:"file_type,index:idx_cv_file"`
	FileName string `orm:"file_name,index:idx_cv_file"`
	Region   string `orm:"region,uniqueindex:ux_cv_key:2"`
	Key      string `orm:"key,uniqueindex:ux_cv_key:1"`
}
// → CREATE INDEX "idx_cv_file" ON "config_version" ("file_type", "file_name")
// → CREATE UNIQUE INDEX "ux_cv_key" ON "config_version" ("key", "region")

type Snippet struct {
	ID int64
	P1 string `gorm:"index:idx_prio,priority:2"`
	P2 string `gorm:"index:idx_prio,priority:1"`
}
// → CREATE INDEX "idx_prio" ON "snippet" ("p2", "p1")
```

A gorm tag may list several index entries on one field (`gorm:"index:idx_a;index:idx_b"`), putting the field in each index. Besides `priority`, the gorm index sub-options `unique` (`index:,unique` is an unnamed unique index), `class:UNIQUE`, `sort:asc` and `where:<predicate>` (a partial index, not available on MySQL) are honoured.

Anything that can't be honoured is an error when the model's schema is resolved, before `AutoMigrate` runs any DDL — so a model never migrates halfway:

- one name used for a unique index on one field and a non-unique one on another;
- two different `where:` predicates on one index name, or one field listed in an index twice with different priorities (an identical repeat, such as gorm's `unique;uniqueIndex`, is the same index);
- a gorm index sub-option LiteORM doesn't support (`expression:`, `length:`, `type:`, `class:FULLTEXT`, `sort:desc`, …) — it is never folded into the index name;
- a value on `unique` other than `true`/`false` (name a unique index with `uniqueindex:<name>` instead).

## Composite primary keys

Tag more than one field `pk` and the key spans all of them, in declaration order, as a table-level `PRIMARY KEY (a, b)` — never auto-increment, since you assign the parts yourself:

```go
type Membership struct {
	TenantID int64 `orm:"tenant_id,pk"`
	UserID   int64 `orm:"user_id,pk"`
	Role     string
}

func (Membership) TableName() string { return "memberships" }
// → PRIMARY KEY ("tenant_id", "user_id")
```

Reads and writes then address a row by its whole key: `repo.Get(ctx, tenantID, userID)`. See [composite keys](composite-keys.md) for the full story.

## Foreign keys are opt-in

By default LiteORM ships belongs-to and has-many relations as **plain columns** — no `FOREIGN KEY` constraint — so additive migration and bulk loads stay simple. When you want the constraint enforced, opt in either globally or per relation.

Globally, pass `orm.WithForeignKeys()` to `AutoMigrate`: every belongs-to relation on the model gets a `FOREIGN KEY` referencing the target's primary key.

```go
err := orm.AutoMigrate[Order](ctx, sess, orm.WithForeignKeys())
```

Per relation, tag the relation field `constraint:fk` and leave the rest as plain columns:

```go
type Order struct {
	ID         int64
	CustomerID int64     `orm:"customer_id"`
	Customer   *Customer `orm:"fk:customer_id,constraint:fk"` // this FK is emitted
}
```

Two rules follow from how the constraint is emitted:

- It is written only into a **newly created** table, so migrate the referenced table first (or use `AutoMigrateAll`, which migrates its arguments in the order you list them). Adding a constraint to a table that already exists is never automatic — it can fail on existing rows — so do that through a reviewable migration.
- `AutoMigrateAll` does not take options, so a global `WithForeignKeys()` rollout calls the generic `AutoMigrate[T]` per model. A single `constraint:fk` tag works under either path, since it lives on the model.

On SQLite, foreign-key enforcement also requires the `foreign_keys` pragma to be on at the connection — see [connecting](connecting.md) for how to set backend pragmas.

## How AutoMigrate emits all of this

`AutoMigrate` is introspection-gated and additive. On a table that does not exist it emits the full `CREATE TABLE` — inline column constraints (`NOT NULL`, `DEFAULT`, `CHECK`), the table-level composite primary key, and any opted-in foreign keys — then runs each `CREATE [UNIQUE] INDEX`. On a table that already exists it only `ADD COLUMN`s fields the database is missing and creates any declared index the live table lacks; it never drops a column, retypes one, or drops an index. So adding an `index` or `unique` tag to a model that already has a table is realized on the next `AutoMigrate`, but removing one — like any destructive change — is a reviewable migration, never a silent `DROP INDEX`.

### Existing indexes are matched by definition

Whether the live table "lacks" an index is decided by what the index is, not what it is called. A model index is satisfied by any live index on the table with the same columns in the same order, the same uniqueness, and an equivalent predicate (compared ignoring case, identifier quoting, whitespace, and parentheses) — whatever its name. A database created by another tool, with indexes named `idx_<table>_<column>`, therefore gets no duplicate `ix_`/`ux_` index next to each one. An index backing a `UNIQUE` table constraint counts too, so a unique column declared as a constraint is not indexed a second time; only the primary key's index is left out of matching.

Two near-misses are reported instead of acted on, because creating the model's index would either duplicate the live one or fail on its name:

- a live index with the same columns and uniqueness but a **different predicate** — typically a full unique index where a [soft-delete](soft-delete.md) model declares a partial one;
- a live index with the model index's **name** but a different definition — for example a single-column leftover where the model now declares a composite index under that name.

`AutoMigrate` leaves both in place and succeeds. `orm.Diff` lists them in `ChangedIndexes`, and `orm.GenerateMigration` emits the reviewable `DROP INDEX` + `CREATE INDEX` that converges the table (with a down script that restores the old index) — see [migrations](migrations.md). A different column order is a different index, so it is created.

This matching uses the backend's index-definition introspection, which all four built-in backends provide. A third-party dialect without it falls back to matching by name.

See [migrations](migrations.md) for the diff and reviewable-migration half of the story.

## See also

- [Migrations](migrations.md) — additive sync, diffing, and reviewable migrations.
- [Composite keys](composite-keys.md) — multiple `pk` fields and keyed access.
- [Soft delete](soft-delete.md) — the partial unique index and the soft-delete column index in context.
- [Errors](errors.md) — the normalized `ErrUniqueViolation` / constraint errors you'll hit.
- [Declaring models](declaring-models.md) — the full tag grammar.
