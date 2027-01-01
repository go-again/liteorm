# Indexes & constraints

Indexes and constraints are declared on your model with struct tags, and [`AutoMigrate`](migrations.md) turns them into DDL when it creates the table. This guide covers the `unique`, `index`, `notnull`, `check`, and foreign-key tags, composite indexes, the partial unique index that keeps [soft delete](soft-delete.md) honest, how an existing database's indexes are recognized, and opt-in foreign-key enforcement.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## The tags at a glance

Every constraint below is a column tag — an option in the comma-separated `orm:"..."` form (or the semicolon-separated `gorm:"..."` form, read natively). A bare `int64 ID` field is the auto-increment primary key by convention, so you rarely tag it.

| I want… | Tag |
| --- | --- |
| a unique column | `unique` |
| a non-unique secondary index | `index` (or `index:name` to name it) |
| a composite index | the same `index:name` on each field (`uniqueindex:name` for a unique one) |
| a unique index that counts soft-deleted rows too | `uniqueindex::includedeleted`, or `uniqueindex:name:includedeleted` to name it ([soft-delete models](#unique-columns-on-soft-delete-models)) |
| a descending index column | `index::desc`, or `index:name:desc` to name the index ([descending columns](#descending-columns)) |
| the `NULL`s last in an index of Postgres | `index::nullslast`, or `index:name:nullslast` to name the index ([the place of `NULL`s](#choosing-the-place-of-nulls)) |
| a `NOT NULL` column | `notnull` |
| a `CHECK` constraint | `check:EXPR` |
| a `DEFAULT` value | `default:VALUE` |
| this relation's FK enforced | `constraint:fk` on the relation field |
| rows deleted with the row they refer to | `ondelete:cascade` on the relation field |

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

`notnull` renders `NOT NULL` on the column, `default:` renders `DEFAULT` (a string default is quoted as a SQL literal; wrap a SQL expression in parentheses to pass it through verbatim; in a gorm tag a value that holds a call, `gen_random_uuid()`, is an expression without them, as in gorm, and `null` is NULL in both tags), and `check:` renders an inline `CHECK (expr)`. Because the native `orm` tag is comma-separated, a `check:` or `default:` expression that itself contains a comma is truncated — use the semicolon-separated `gorm` tag for those:

```go
Age int `gorm:"column:age;check:age BETWEEN 0 AND 150"`
```

A gorm check may name its constraint, as in `check:age_range,age BETWEEN 0 AND 150`: a first comma-separated part of letters, digits, `_` and `-` is the name, and the rest is the expression the column's `CHECK` carries; the constraint is declared unnamed on every backend.

The default of a boolean field may be `true`, `t` or `1`, `false`, `f` or `0`, in any case and with or without quotes, and is stored as that value on every backend. A spelling that the server would refuse, or store as text, is written as its own: SQL Server gets `1` for `true`, Postgres `true` for `1`, and SQLite `1` for `'true'`. Any other default on a column that isn't text reaches the server as written, and the backends don't accept the same spellings. This works on all four:

| Column | Write | Refused |
| --- | --- | --- |
| `time.Time` | `default:(CURRENT_TIMESTAMP)` | `default:CURRENT_TIMESTAMP` by MySQL, whose column is `DATETIME(6)` |

The database applies a default only when an `INSERT` leaves the column out, and LiteORM writes every field. For a zero value to mean the default, add [`omitzero`](declaring-models.md#zero-values-and-defaults) (a `default:` in a gorm tag has it on). For a creation time that LiteORM itself writes, use [`autocreatetime`](declaring-models.md#timestamp-stamping) instead.

## Unique columns

`unique` emits a `CREATE UNIQUE INDEX` named `ux_<table>_<column>`, run right after the `CREATE TABLE`:

```go
type Post struct {
	ID   int64
	Slug string `orm:"slug,unique"`
}

func (Post) TableName() string { return "posts" }
// → CREATE UNIQUE INDEX "ux_posts_slug" ON "posts" ("slug")
```

`uniqueindex:name` does the same under the name you give; in the gorm tag that is `uniqueIndex:name`. A named unique index keeps its name, and when several fields share it they form one composite unique index (see [composite indexes](#composite-indexes)) — never one stricter single-column index per field.

A violation surfaces as a normalized `liteorm.ErrUnique` regardless of backend — see [errors](errors.md), also for how to tell [which index](errors.md#finding-out-which-constraint) it was.

### Unique columns on soft-delete models

On a [soft-delete](soft-delete.md) model, `AutoMigrate` scopes every unique index to live rows (`... ("slug") WHERE "deleted_at" IS NULL`, or a functional index on MySQL), so a soft-deleted row releases its value, except on MariaDB and MySQL before 8.0.13, where it stays a plain unique index over all rows; the model also gets a plain index on its soft-delete column. [Soft delete](soft-delete.md#unique-columns-are-freed-on-soft-delete) covers both indexes and the per-backend rules.

To have the index cover the deleted rows as well, so that a deleted row keeps its value, end the option with `includedeleted`: `uniqueindex::includedeleted` for the column's own index, `uniqueindex:name:includedeleted` for a named one ([more](soft-delete.md#keeping-the-value-of-a-deleted-row-taken)).

## Secondary indexes

`index` emits a plain `CREATE INDEX` named `ix_<table>_<column>`, or the name you give with `index:name`. Under `orm.UseNamingStrategy(orm.GormNaming)` an unnamed index — unique or not, the soft-delete column's included — takes gorm's name instead, `idx_<table>_<column>` ([long ones](#long-index-names) are shortened). A `ux_` or `ix_` name longer than 63 bytes, the most every backend keeps, is cut and ends in a hash of the full name, so it is the same on every run and backend:

```go
type Event struct {
	ID        int64
	UserID    int64     `orm:"user_id,index"`               // → ix_event_user_id
	Kind      string    `orm:"kind,index:idx_event_kind"`   // → idx_event_kind
	CreatedAt time.Time `orm:"created_at,index"`
}
```

A column tagged both `unique` and `index` gets only the unique index, which already serves lookups — when that unique index covers every row. A unique index that constrains only some rows, one with a `where:` predicate or one scoped to live rows on a [soft-delete](soft-delete.md) model, can't serve a lookup over all rows, so the plain index is created beside it. Under `GormNaming`, where both would be named `idx_<table>_<column>`, the unique index keeps that name and the plain one is `ix_<table>_<column>`.

### Long index names

`GormNaming` shortens a long `idx_` name exactly as gorm does: one of more than 64 characters is cut to 64 that end in a hash of the full name, and on Postgres, which keeps 63 bytes of an identifier, one of more than 63 to 63. A migration that drops an index by gorm's name therefore finds it.

An index that exists keeps the name it has, whichever version of gorm or LiteORM chose it: `AutoMigrate` [matches it by its definition](#existing-indexes-are-matched-by-definition), not by its name, and builds no second one. So read the name from the database before you drop an old index with a long name.

A name you give in a tag is used as you wrote it on every backend; keep it within 63 bytes.

## Composite indexes

Fields that name the same index form **one** composite index over all of them. Columns are ordered by priority (lowest first), and fields with equal priority keep their declaration order; a field without a priority has priority 10, so it sorts after any field given a lower one.

The native tag attaches the priority, and a [direction](#descending-columns), to the name with colons — `index:<name>:<priority>` or `uniqueindex:<name>:<priority>` — because the `orm` tag is comma-separated and a separate option couldn't say which index it belongs to. The gorm tag uses gorm's own sub-option syntax, `index:<name>,priority:<n>`:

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

A gorm tag may list several index entries on one field (`gorm:"index:idx_a;index:idx_b"`), putting the field in each index. Besides `priority`, the gorm index sub-options `unique` (`index:,unique` is an unnamed unique index), `class:UNIQUE`, `sort:asc`, `sort:desc`, [`length:<n>`](#prefix-lengths) `where:<predicate>` (a partial index; MySQL accepts only one form, see below) and `composite:<name>` (fields that leave the index name empty and give the same `composite:` share one index, named after the table and `<name>`; it means nothing beside an index name) are honored, and so are LiteORM's own [`includeDeleted`](#unique-columns-on-soft-delete-models) and [`nullsFirst` and `nullsLast`](#choosing-the-place-of-nulls), which gorm ignores.

In the native `orm` tag, an index sub-option given as its own comma-separated option (`index:idx,priority:2`, `index:idx,where:…`) is an error, since it can't say which index it belongs to: write the priority, the direction, the [place of `NULL`s](#choosing-the-place-of-nulls) and the [prefix length](#prefix-lengths) as `index:<name>:<priority>:desc:nullslast:length=<n>`, with [`:includedeleted`](#unique-columns-on-soft-delete-models) after them in a `uniqueindex`, and use the gorm tag for a `where:` predicate.

Anything that can't be honored is an error when the model's schema is resolved, before `AutoMigrate` runs any DDL — so a model never migrates halfway:

- one name used for a unique index on one field and a non-unique one on another;
- two different `where:` predicates on one index name, or one field listed in an index twice with different priorities, directions, places of `NULL`s or lengths (an identical repeat, such as gorm's `unique;uniqueIndex`, is the same index);
- a gorm index sub-option LiteORM doesn't support (`expression:`, `type:`, `class:FULLTEXT`, …) — it is never folded into the index name;
- a prefix length that is not a whole number;
- `includedeleted` on a plain index, which holds the deleted rows anyway;
- a value on `unique` other than `true`/`false` (name a unique index with `uniqueindex:<name>` instead);
- on MySQL 8.0.13 and later, a `where:` predicate other than `<column> IS NULL`: MySQL has no partial indexes, and only that form can be built as a functional index; on MariaDB and MySQL before 8.0.13, any `where:` predicate. Both are reported by `AutoMigrate` before any DDL;
- `nullsfirst` or `nullslast` on a database other than Postgres, also reported by `AutoMigrate` before any DDL.

## Descending columns

An index column is ascending unless its tag says otherwise. In the native tag the direction is the last part of the index option, `asc` or `desc`, after the name and the optional priority; `index::desc` and `uniqueindex::desc` are the field's own unnamed index. In the gorm tag it is `sort:desc`:

```go
type Reading struct {
	ID     int64
	Sensor int64     `orm:"sensor,index:ix_reading_latest:1"`
	At     time.Time `orm:"at,index:ix_reading_latest:2:desc"`
	Level  int64     `orm:"level,index::desc"`
}
// → CREATE INDEX "ix_reading_latest" ON "reading" ("sensor", "at" DESC)
// → CREATE INDEX "ix_reading_level" ON "reading" ("level" DESC)

type Sample struct {
	ID     int64
	Sensor int64     `gorm:"index:ix_sample_latest,priority:1"`
	At     time.Time `gorm:"index:ix_sample_latest,priority:2,sort:desc"`
}
// → CREATE INDEX "ix_sample_latest" ON "sample" ("sensor", "at" DESC)
```

A database reads an index in both directions, so an index on one column needs no direction: the ascending one serves `Desc` as well. A direction matters in a composite index whose columns are ordered differently, as above, for `ORDER BY sensor, at DESC`. `index:desc` alone is an error, since it would name the index `desc`.

The direction is part of the index's definition. When it changes in the model, the live index is a [changed index](migrations.md#changed-indexes).

## Prefix lengths

MySQL and MariaDB index a `TEXT` or `BLOB` column only up to a given length, and limit how long an index key may be. `length=<n>`, the last part of the index option in the native tag (only `includedeleted` follows it), makes the index hold the first `n` characters of the column (bytes, for a binary column). In the gorm tag it is `length:<n>`:

```go
type Page struct {
	ID   int64
	Site int64  `orm:"site,uniqueindex:ux_page_url:1"`
	URL  string `orm:"url,size:max,uniqueindex:ux_page_url:2:length=191"`
	Body string `orm:"body,size:max,index::length=40"`
}
// MySQL → CREATE UNIQUE INDEX `ux_page_url` ON `page` (`site`, `url`(191))
// MySQL → CREATE INDEX `ix_page_body` ON `page` (`body`(40))
// Postgres → CREATE UNIQUE INDEX "ux_page_url" ON "page" ("site", "url")

type Clip struct {
	ID  int64
	Key string `gorm:"type:bytes;uniqueIndex:ux_clip_key,length:255"`
}
```

The other backends have no prefix indexes (`dialect.SchemaRules.IndexPrefixLength` is off), so the option does nothing there and the index holds the whole column. That matters for a unique index: on MySQL two values that share their first `n` characters collide, elsewhere they don't. Choose a length the values never exceed, or don't rely on either.

The prefix length is part of the index's definition: a live index with the same one satisfies the model's, and one with another length is a [changed index](migrations.md#changed-indexes). A length that covers the whole column (`length=255` on a `VARCHAR(255)`) is the same as none, as it is for the server. An index with a prefix length doesn't serve a foreign key.

## NULLs in a unique index

A unique index admits any number of rows whose key holds a NULL, on every backend: two users without an email don't collide on `email`. SQL Server's own unique indexes treat two NULLs as equal, so there `AutoMigrate` builds the index of a nullable column as a filtered one, `CREATE UNIQUE INDEX … WHERE [email] IS NOT NULL`, with one such condition per nullable column of a composite key. A column is nullable unless it is tagged `notnull` or is part of the primary key, whatever the Go type of its field.

SQL Server doesn't accept a filtered index as the target of a foreign key, so tag a unique column that other tables reference `notnull`. A plain unique index that already exists on a nullable column there is a changed index: `AutoMigrate` leaves it and [says so](migrations.md#changed-indexes).

## NULLs in index order

A typed order term sorts [NULL as the smallest value](query-reading.md#where-nulls-sort) on every backend. SQLite, MySQL and SQL Server keep NULLs that way in an index too; Postgres keeps them as the largest. So on Postgres `AutoMigrate` builds an index column that can hold a NULL as `NULLS FIRST`, and one index serves the column in both directions, `Asc` read forward and `Desc` read backward:

```go
type Task struct {
	ID    int64
	DueAt *time.Time `orm:"due_at,index"`
	Title string     `orm:"title,index"`
	Added *time.Time `orm:"added,index,notnull"`
}
// Postgres → CREATE INDEX "ix_task_due_at" ON "task" ("due_at" NULLS FIRST)
// Postgres → CREATE INDEX "ix_task_title" ON "task" ("title")
// Postgres → CREATE INDEX "ix_task_added" ON "task" ("added")
```

A [descending](#descending-columns) column that can hold a NULL is `DESC NULLS LAST` there, which is what `Desc` asks for.

This holds for every index of the model: plain, unique, composite (column by column), partial, and the one on the soft-delete column. A column can hold a NULL when its field's Go type can read one and it is neither tagged `notnull` nor part of the primary key. The types that can: a pointer, a slice, a map, a `sql.Null` type or another `Scanner`. A [codec](field-codecs.md#notes) changes that only when it reads NULL itself. A soft-delete column is nullable even with `notnull`. The order term follows the same rule, so it can read the index.

An index on the same columns with another direction than the model's, on any backend, or with another NULL order on Postgres, made by hand or by another tool, is a [changed index](migrations.md#changed-indexes): it still enforces and finds the same rows, but a typed order may not be able to read it, so the query sorts the table instead. An index of a kind that keeps no order, such as a hash or GIN index, has no direction or NULL order and is matched by its columns.

### Choosing the place of NULLs

`nullsfirst` and `nullslast`, after the direction in the index option, put the `NULL`s of a column where you say in an index of Postgres. Use them for an index that is there already, made by a plain `CREATE INDEX` or by another tool, which the model is to describe as it is, or for a query that orders with [`NullsFirst()` or `NullsLast()`](query-reading.md#where-nulls-sort):

```go
type Job struct {
	ID       int64
	Queue    string     `orm:"queue,notnull,index:ix_job_next:1"`
	RunAt    *time.Time `orm:"run_at,index:ix_job_next:2:nullslast"`
	Finished *time.Time `orm:"finished,index::desc:nullsfirst"`
}
// Postgres → CREATE INDEX "ix_job_next" ON "job" ("queue", "run_at")
// Postgres → CREATE INDEX "ix_job_finished" ON "job" ("finished" DESC)
```

`NULLS LAST` ascending and `NULLS FIRST` descending are what Postgres does without a word, so the statements show neither. A typed `Asc` or `Desc` without an explicit placement can't read such an index. In the gorm tag the options are `nullsFirst` and `nullsLast`: `gorm:"index:ix_job_next,priority:2,nullsLast"`.

SQLite, MySQL, MariaDB and SQL Server have one place for `NULL`s in an index, below every value. A model with either option is an error there, which matches `liteorm.ErrUnsupported`.

## Composite primary keys

Tag more than one field `pk` and the key spans all of them, in declaration order, as a table-level `PRIMARY KEY (a, b)`. No part of it is auto-increment unless its tag says `autoincrement`; see [composite keys](composite-keys.md#a-part-the-database-generates).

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

`constraint:-` does the reverse: it keeps `WithForeignKeys()` off the relation.

Three rules follow from how the constraint is emitted:

- It is written only into a **newly created** table, so migrate the referenced table first (or use `AutoMigrateAll`, which migrates its arguments in the order you list them). A table that already exists keeps the constraints it has, unless you ask [for the missing ones](#constraints-on-a-table-that-exists).
- `WithForeignKeys()` applies to one model with `AutoMigrate[T]` and to every model of the set with `AutoMigrateAll`. For the constraint on some relations only, use the tag, which lives on the model.
- The column has to have the type of the key. LiteORM gives a new column with a constraint the type that the live key has in the database, also where the model says another one: a table made by another program with an `INT` or a `UUID` key, for a field that would be a `BIGINT` or a text. A `type:` on the field itself is kept. On SQL Server text and binary keys need the same length too, which the `size:` of the field has to give.

The column it refers to has to hold each value in one row only. The primary key does, when it is a single column; any other column needs a unique index of its own, over all rows. A part of a composite key is not enough, and neither is a [unique index that leaves out the soft-deleted rows](soft-delete.md#keeping-the-value-of-a-deleted-row-taken), for which there is `uniqueindex::includedeleted`. `AutoMigrate` returns an error that says so before it creates the referring table.

### Constraints on a table that exists

When a tag declares a constraint that the existing table lacks or has with other actions, `AutoMigrate` logs a warning at every start and `GenerateMigration` notes it in a comment; `Diff` compares columns and indexes only. To have the missing ones added on Postgres, MySQL, MariaDB and SQL Server, ask for them:

```go
err := orm.AutoMigrateAll(ctx, db, []any{Order{}, Customer{}}, orm.WithMissingForeignKeys())
```

- It adds every constraint that the call would give a new table: those the tags declare, and with `WithForeignKeys()` beside it those of all belongs-to relations. They come last, when every table of the call exists, so the models can be listed in any order and refer to one another in a circle.
- On Postgres and SQL Server the constraints that count are those of the table which its name alone means, in the first schema of the `search_path` that has it, or in the login's default schema and then `dbo`.
- A constraint between the same columns counts as the model's under any name and is not added again. One with other actions stays, with the warning; drop it yourself and run `AutoMigrate` again to get the model's. A constraint over several columns, which a model can't declare, counts for each of them.
- The server checks every row. If rows refer to nothing, `AutoMigrate` returns the server's error with the table and the columns, and it matches `liteorm.ErrForeignKey`. The tables are done one after another, so the constraints added before it stay; repair the rows and run it again. `SELECT … FROM orders o WHERE o.customer_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM customers c WHERE c.id = o.customer_id)` finds them beforehand.
- **The check locks the tables**, for as long as it takes to read the referring one. On Postgres both tables can be read meanwhile, but not written; MySQL and MariaDB copy the referring table and refuse writes to it; SQL Server lets nobody read or write either. On a large table in use, choose the time for it, or write a migration in the server's own steps, such as `NOT VALID` and `VALIDATE CONSTRAINT` on Postgres.
- **SQLite can't add a constraint to a table that exists.** When one is missing there, `AutoMigrate` returns an error that names the tables and the columns and matches `errors.ErrUnsupported`, before it changes anything. Rebuild the table: create a new one with the constraint, copy the rows, drop the old one and rename the new one, in a [migration](migrations.md#the-migration-runner) of your own. Turn `PRAGMA foreign_keys` off for it, [as shown there](migrations.md#steps-that-cant-run-in-a-transaction): dropping the old table otherwise deletes the rows that cascade from it. A program that runs on SQLite and on a server passes the option only where it works.

### What happens to the referring rows

Without more, the database refuses to delete a row while others refer to it, and the error is `liteorm.ErrForeignKey`. `ondelete:` and `onupdate:` name something else to do when the row is deleted, or when its key changes. They ask for the constraint too, so `constraint:fk` isn't needed beside them:

```go
type Order struct {
	ID         int64
	CustomerID int64     `orm:"customer_id"`
	ReviewerID *int64    `orm:"reviewer_id"`
	Customer   *Customer `orm:"fk:customer_id,ondelete:cascade,onupdate:cascade"`
	Reviewer   *User     `orm:"fk:reviewer_id,ondelete:set null"`
}
```

| Action | What the database does with the referring rows | Where |
| --- | --- | --- |
| `no action` (the default) | refuses the statement | everywhere |
| `restrict` | refuses it too, and at once even when the constraint is a deferred one | all but SQL Server |
| `cascade` | deletes them, or gives them the new key | everywhere |
| `set null` | sets the column to NULL; an error for a `notnull` or key column | everywhere |
| `set default` | sets the column to its default | SQLite, Postgres, SQL Server |

An action that the backend lacks is an error when the table is created. MySQL and MariaDB accept `SET DEFAULT` and then refuse the delete, so LiteORM refuses it there. A `gorm` tag says the same as `constraint:OnUpdate:CASCADE,OnDelete:SET NULL`; the name it can give the constraint counts only [under `GormNaming`](#the-constraints-name). In code the actions are `orm.ForeignKeyCascade` and so on: `orm.IntrospectAllForeignKeys` returns those of the live tables.

SQL Server refuses a table that two cascading ways lead to from the same row (*may cause cycles or multiple cascade paths*), such as an order with two users that both cascade, or a tree whose `parent_id` cascades. The error of `AutoMigrate` lists the relations whose constraints the statement had: leave one of them at `no action` and delete its rows yourself.

MySQL and MariaDB have limits of their own, which show when the row is deleted or its key changes. The statement is an error then, and nothing changes:

- `onupdate:cascade` and `onupdate:set null` don't work for a relation of a table to itself: changing a key that other rows of the table refer to is `liteorm.ErrForeignKey`, as with `no action`.
- `no action` is looked at for each row as it goes, not at the end of the statement. Deleting a parent and its child in one statement can be refused, where the other databases accept it.
- A cascade goes 15 levels deep at most, which a tree that refers to itself can exceed.

MySQL 9 and later run the actions in a new way that has two faults, seen in 9.7 and 26.10. MySQL 8 and MariaDB don't have them, nor does a newer MySQL when the server is started with `innodb_native_foreign_keys=ON`, which is off by default. **Set it if you use `ondelete:` in such a schema:**

- **It can leave rows that refer to nothing, without an error.** That takes a table with two foreign keys to the same other table, of which the first has `ondelete:cascade`, and a third table that refers to it with an action: posts with an author and a reviewer, and comments on the posts. Deleting a user deletes the posts they wrote, and can then leave out the action for the posts they reviewed. `AutoMigrate` logs a warning that names the tables, at every start, as long as the option is off. It warns whichever of the two keys came first: the server doesn't show that, and restoring a dump can change it.
- In a tree with `ondelete:cascade` whose rows other tables refer to with an action, such as categories with their posts, deleting a row with grandchildren can fail with *Foreign key cascade delete/update exceeds max tables limit of 30* (error 6575).

What the database does by itself, LiteORM doesn't see: no [hooks](hooks.md) run for the referring rows, no [observer](observability.md) hears of them, and a [search index](sqlite-search.md) that hooks keep in sync still holds them, so use one that triggers keep in sync there. A [soft delete](soft-delete.md#foreign-keys-see-no-delete) is an `UPDATE` and sets off no action.

### Declaring it on the other side

A has-many or has-one field can carry the tag as well. The constraint is still one of the other table, since that has the column:

```go
type Customer struct {
	ID     int64
	Orders []Order `orm:"fk:customer_id,ondelete:cascade"` // on the orders table
}
```

- When the other model has a belongs-to back, it is one constraint, which either field can declare. If both name an action, they have to agree.
- Without a belongs-to back, the other model's own migration can't know of it. Migrate the two with one `AutoMigrateAll`, the referenced one first; `AutoMigrate` of the one alone is an error unless both tables exist.
- On a many-to-many field the tag puts a constraint on both columns of the join table, so that `ondelete:cascade` removes the links of a deleted row. The join table is created once both tables exist, so in `AutoMigrateAll` their order doesn't matter. `WithForeignKeys()` alone adds none to join tables.
- A polymorphic relation can't have one, because its column refers to several tables: the tag is an error there.

### The constraint's name

LiteORM declares a foreign key without a name, and the database picks one, such as `orders_customer_id_fkey` on Postgres. Under `orm.UseNamingStrategy(orm.GormNaming)` it gives the constraint the name gorm gives it, so that a migration written for a gorm database (`ALTER TABLE orders DROP CONSTRAINT fk_orders_customer`) finds it:

| The constraint of | Name |
| --- | --- |
| a belongs-to field | `fk_<table>_<field>`: `Customer` of `orders` is `fk_orders_customer` |
| a has-many or has-one field, also when the tag is on the belongs-to on the other side | `fk_<table>_<field>` of the model with that field: `Orders` of `customers` is `fk_customers_orders`, although the constraint is on `orders` |
| a many-to-many field | `fk_<join table>_<type>`, one for each of the two types: `fk_user_teams_user` and `fk_user_teams_team`; between rows of one type the second ends in the field's name |

A gorm tag can name the constraint itself, before a comma: `constraint:fk_buyer,OnDelete:CASCADE`. Where both sides of a relation have a tag, the name of the has-many or has-one side counts, as in gorm. `constraint:fk_buyer` without a comma gives no name, nor does an `orm` tag, and on a many-to-many field a name is ignored, since it can't be that of two constraints.

A longer name than 64 characters is cut to 64 that end in a hash of the full name, and on Postgres one longer than 63 to 63, both exactly as gorm does. A name from a tag is used as it is.

A constraint that exists is matched by its columns, not by its name: none is renamed, and none is added beside it because its name is another. `orm.IntrospectAllForeignKeys` returns the live names, in `Name`, so that a migration can look for the constraint it drops:

```go
keys, err := orm.IntrospectAllForeignKeys(ctx, db)
for _, fk := range keys["orders"] {
	if fk.FromColumn == "customer_id" {
		_, err = db.Exec(ctx, `ALTER TABLE orders DROP CONSTRAINT `+fk.Name)
	}
}
```

A constraint over several columns is one entry for each, all with its name. SQLite's catalog has no names, so `Name` is empty there. MySQL before 8.0.19 says `DROP FOREIGN KEY`.

On SQLite, enforcement also needs the `foreign_keys` pragma, which `sqlite.Open` turns on for every connection; only a `sqlite.OpenConfig` call with your own pragma list has to include it — see [connecting](connecting.md).

## How AutoMigrate emits all of this

`AutoMigrate` is introspection-gated and additive: a failed catalog read is returned as an error, never taken for a missing table. On a table that does not exist it emits the full `CREATE TABLE` — inline column constraints (`NOT NULL`, `DEFAULT`, `CHECK`), the table-level composite primary key, and any opted-in foreign keys — then runs each `CREATE [UNIQUE] INDEX`. On a table that already exists it only `ADD COLUMN`s fields the database is missing, each with its `DEFAULT` and its `CHECK`, and with `NOT NULL` [if it has a default](migrations.md#additive-sync-with-automigrate), and creates any declared index the live table lacks (a `nomigrate` field is never created or added, and can't carry an index); it never drops a column, retypes one, or drops an index (except to replace a changed one, when `orm.WithReplaceChangedIndexes` asks for that). So adding an `index` or `unique` tag to a model that already has a table is realized on the next `AutoMigrate`, but removing one — like any destructive change — is a reviewable migration, never a silent `DROP INDEX`: the live index no longer matches any model index, and `orm.Diff` reports it (see below).

### Existing indexes are matched by definition

Whether the live table "lacks" an index is decided by what the index is, not what it is called. A model index is satisfied by any live index on the table with the same columns in the same order, the same uniqueness, an equivalent predicate, the same [directions](#descending-columns), on MySQL the same [prefix lengths](#prefix-lengths) and, on Postgres, the same [NULL order](#nulls-in-index-order) — whatever its name. Predicates are compared in a canonical form that ignores keyword case, the quoting and letter case of a column name where the database ignores them too (on Postgres `"Name"` and `name` are two columns, and stay different), whitespace between tokens, parentheses that can't change the meaning, and the way a catalog re-renders an expression: the casts Postgres adds itself, on a constant (`'a'::text`, `(0)::numeric`) or widening a column (`(kind)::text`, where a cast that can change the value, such as `x::integer`, counts), a negative constant stored as `'-1'::integer` or `(-1)`, `!=` vs `<>`, an `IN` list stored as `= ANY (ARRAY[…])`, as a chain of `=` joined by `OR`, or (with one element) as a plain `=`, `NOT IN` stored as `<>` joined by `AND`, and `BETWEEN` stored as a `>=` / `<=` pair. String literals are compared by their value, so on Postgres `E'a\\b'` equals the `'a\b'` the catalog stores. (With `standard_conforming_strings` off, Postgres prints a backslash doubled, and a predicate that holds one is reported as changed.) A predicate a backend re-renders in some other way is reported as changed on every `Diff`, never silently treated as equal; write it the way the catalog stores it to keep `Diff` quiet. A database created by another tool, with indexes named `idx_<table>_<column>`, therefore gets no duplicate `ix_`/`ux_` index next to each one. An index backing a `UNIQUE` table constraint counts too, so a unique column declared as a constraint is not indexed a second time; only the primary key's index is left out of matching. A model index is always of the kind a plain `CREATE INDEX` builds: a b-tree, or on MySQL whatever the table's engine builds (a hash index on a `MEMORY` table). A live index of another kind keeps no order, or no key, a model index can count on, so it never satisfies one, whatever its columns: a Postgres hash, GiST, GIN, BRIN or other non-`btree` index, a MySQL or MariaDB `FULLTEXT`, `SPATIAL` or `VECTOR` index, and a SQL Server columnstore, XML, spatial or hash index. The model's index is created beside it. If the live index has the model index's name, nothing can be created under that name: the live index is reported as [changed](migrations.md#changed-indexes), with a warning on every `AutoMigrate`, and `orm.WithReplaceChangedIndexes` refuses to replace it, since no statement could restore it (see [below](#indexes-that-cant-be-restored)). Rename one of the two to have both.

Some properties of a live index are not compared, because a model can't declare them: a collation or operator class of a key column, `INCLUDE` columns, storage parameters, clustering. Neither is a prefix length of a non-unique index whose model declares none. Such an index satisfies the model's when the rest matches, and `Diff` doesn't report the property.

Two properties are compared even though the model doesn't declare them, because they change which rows a unique index refuses: a **prefix length** on MySQL and MariaDB (`UNIQUE (email(10))`: two values that share their first ten characters collide) and **`NULLS NOT DISTINCT`** on Postgres (two NULLs collide). A unique index with either does not satisfy the model's. It is reported as [changed](migrations.md#changed-indexes), with the property named in the warning and in `IndexChange.Difference`, and it stays: `orm.WithReplaceChangedIndexes` doesn't replace it, because the model's index accepts rows this one refuses, and somebody may count on that. `IndexChange.Kept` says so. To replace it, run the statements `orm.GenerateMigration` writes commented out; to keep it without the warning, declare the prefix length in the model, or take the index out of the model (`Diff` then lists it in `RemovedIndexes`).

If you drop an index in a migration of your own, run `AutoMigrate` again after it: an old index satisfies the model's until it is gone, so nothing was created next to it ([using hand-written migrations with AutoMigrate](migrations.md#using-hand-written-migrations-with-automigrate)).

Two near-misses are reported instead of acted on, because creating the model's index would either duplicate the live one or fail on its name:

- a live index with the same columns and uniqueness but a **different predicate** — typically a full unique index where a [soft-delete](soft-delete.md) model declares a partial one — a different **direction** of a column, another **prefix length** than the one the model declares, a prefix length or `NULLS NOT DISTINCT` on a unique index or, on Postgres, a different [NULL order](#nulls-in-index-order);
- a live index with the model index's **name** but a different definition — for example a single-column leftover where the model now declares a composite index under that name.

`AutoMigrate` leaves both in place and succeeds, logging a line for each that names both indexes and how they differ. `orm.WithChangedIndexReport` hands them to your code, `orm.WithReplaceChangedIndexes` makes `AutoMigrate` replace them, `orm.Diff` lists them in `ChangedIndexes`, and `orm.GenerateMigration` emits the reviewable `DROP INDEX` + `CREATE INDEX` that converges the table (with a down script that restores the old index) — see [changed indexes](migrations.md#changed-indexes). A different column order is a different index, so it is created.

An index a foreign key needs is not replaced. When the changed index is the only one that serves the foreign key, and the model's index can't take over, `AutoMigrate` with `orm.WithReplaceChangedIndexes` returns an error that names the index and the foreign key before it changes the table, and `orm.GenerateMigration` writes the replacement commented out behind a note that says the same. There are two such cases:

- **The foreign key references the index**, from any table. It needs a unique index (or a `UNIQUE` constraint) over exactly the columns it references and every row. On SQLite, MySQL and MariaDB the model's index takes over when it is one; on Postgres and SQL Server the foreign key is bound to the index it was created with. MySQL (with `restrict_fk_on_non_standard_key` off) and MariaDB also let a foreign key reference columns that only lead an index; that index is replaced only by a unique one over exactly those columns.
- **The table's own foreign key uses the index**, on MySQL and MariaDB, which need an index that starts with the referencing columns in their order. The model's index takes over when it does. The other backends need no index there.

To go on, either keep the index by giving the model the same definition or leaving the option out, or drop the foreign key in a migration and replace the index after it. The foreign key can come back only if a unique index over exactly its columns covers every row, which a soft-delete model's live-rows index does not: reference the primary key instead.

### A foreign key that references a non-unique key on MySQL

MySQL has a setting, `restrict_fk_on_non_standard_key`, on by default, for a foreign key whose referenced columns are not exactly the columns of a unique index: one that references a plain index, or the first columns of a longer unique one. Such a key can only have been created with the setting off, or by a server without it. While the setting is on, MySQL refuses to change the *referenced* table at all, even to add a column or rename it, with an error that names neither the foreign key nor the setting (`Cannot drop index '<unknown key name>'`).

`AutoMigrate` looks for such a foreign key before it changes an existing table. When the table needs a change, it returns an error that names the foreign key, the table it is on and the columns, and leaves the table as it is. Do one of these, then run it again:

- create a unique index over exactly the referenced columns: MySQL accepts that `CREATE UNIQUE INDEX`, and `AutoMigrate` makes it itself when the model declares that index and needs no other change before it;
- drop the foreign key;
- turn the setting off for the server or the session (`SET SESSION restrict_fk_on_non_standard_key = OFF`, which needs a privilege).

MariaDB has no such setting and is not affected.

### Indexes that can't be restored

An index that could not be restored is not replaced. The down script of a generated migration recreates the live index as it was: its columns with their direction, NULL order, collation, operator class and prefix length, its uniqueness and predicate, `INCLUDE` columns, `NULLS NOT DISTINCT`, storage parameters, tablespace and deferral on Postgres, and clustering on SQL Server. (An index's comment, its visibility on MySQL and MariaDB, and its lock options on SQL Server are not read, so they don't come back.) For an index with a property that can't be restored, `AutoMigrate` with `orm.WithReplaceChangedIndexes` returns an error that names the index and the property before it changes the table, and `orm.GenerateMigration` writes the replacement commented out. These are:

| Backend | Properties that stop a replacement |
| --- | --- |
| Postgres | an access method other than `btree` (`hash`, `gin`, …), an exclusion constraint, the table's `REPLICA IDENTITY` or `CLUSTER` setting on the index |
| MySQL, MariaDB | a `FULLTEXT`, `SPATIAL` or `VECTOR` index |
| SQL Server | an index type other than clustered and nonclustered rowstore (columnstore, XML, …), `IGNORE_DUP_KEY`, a fill factor, data compression, a filegroup or partition scheme other than the default |
| All | a predicate that is more than one plain expression as the catalog stores it, such as one with a comment in it |

Replace such an index by hand. When its columns are not the model's, giving the model's index another name keeps both.

Each live index is claimed by at most one model index, in a fixed order that doesn't depend on field, tag or catalog order:

1. A model index takes the live index with its own name if the definitions match.
2. A model index still without one takes a live index with the same definition under another name. A live index named after another model index is reserved for that index, until that index has found its own exact match elsewhere; then it is free for any model index whose definition it has.
3. A model index still without one takes the live index with its own name (the definitions differ, so it is reported as superseded), or else an unclaimed live index with the same columns and uniqueness but another predicate, direction or NULL order (never one still reserved for another model index).
4. Whatever is left is created. No index is ever created under a name a live index on the table holds, so `AutoMigrate` can't fail on its own table with "index already exists": a model index that reaches this step had no exact match, so the live index with its name was reserved for it and is reported as superseded instead.

For example, with model indexes `idx_a (x)` and `idx_b (y)` and live indexes `idx_a (y)` and `idx_other (x)`, `idx_a` is satisfied by `idx_other`, and the live `idx_a`, no longer needed by its namesake, satisfies `idx_b`: nothing is built or reported, though the names are crossed.

So a live index the model still declares is never reported as superseded by another model index, and when two model indexes could replace the same live index, only one does: one with a generated name (`ux_`/`ix_…`) before one you named, otherwise the first by name. The other is created. For example, with a leftover single-column `idx_cv_file (file_type)` and a model that declares both a plain index on `file_type` and a composite `idx_cv_file (file_type, file_name)`, the leftover is reported as superseded by the composite index and the plain index is created next to it.

Index names are compared per table, but SQLite and Postgres keep index names unique across the whole schema (MySQL and SQL Server per table). On those two, an explicitly named index — `index:idx_x` — whose name an index on another table already uses fails with "already exists" on every `AutoMigrate`. Give each named index a name unique in the schema, for instance by including the table name; the generated `ux_`/`ix_<table>_<column>` names already are.

A live index that no model index claims is reported in `orm.Diff`'s `RemovedIndexes` (`AutoMigrate` doesn't look at it), and `orm.GenerateMigration` emits its `DROP INDEX` **commented out**, for review. That is how an index you removed from the model shows up, and how a database whose indexes are stricter than the model's becomes visible — for example per-column unique indexes on `a` and `b` where the model now declares one composite unique index on `(a, b)`. Two kinds of unclaimed index are not reported: a non-unique index whose first key column is a foreign-key column (a foreign key may need it; MySQL creates one for every foreign key), and an expression index. An index of another kind than a plain `CREATE INDEX` builds is reported whatever its first column, since the index a foreign key needs is a plain one. One without key columns, such as a SQL Server columnstore index, lists the columns it covers in `IndexInfo.Columns`; a table stored as a clustered columnstore index has it reported over every column of the table.

An expression index — one with a key part that is not a plain column, such as `lower(name)` — can't be compared by definition. It satisfies the model index with its name and is otherwise ignored: it is never reported as changed or removed.

This matching uses the backend's index-definition introspection, which all four built-in backends provide. A third-party dialect without it falls back to matching by name, and reports no changed or removed indexes.

See [migrations](migrations.md) for the diff and reviewable-migration half of the story.

## See also

- [Migrations](migrations.md) — additive sync, diffing, and reviewable migrations.
- [Composite keys](composite-keys.md) — multiple `pk` fields and keyed access.
- [Soft delete](soft-delete.md) — the partial unique index and the soft-delete column index in context.
- [Errors](errors.md) — the normalized `ErrUnique` / constraint errors you'll hit.
- [Declaring models](declaring-models.md) — the full tag grammar.
