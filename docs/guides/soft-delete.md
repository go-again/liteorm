# Soft delete

A soft delete marks a row as deleted instead of removing it, so the data stays recoverable and your history stays intact. In LiteORM you opt a model in with one field, and the [orm repository](orm.md) handles the rest: deletes become updates, reads exclude deleted rows by default, and explicit scopes let you see them when you need to.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Opting in

Add a timestamp field tagged `softdelete`. It must be a nullable time — `sql.NullTime`, `*time.Time`, `sql.Null[time.Time]`, or the like of a type of your own such as `*LocalTime` with `type LocalTime time.Time` — null while the row is live, set to the deletion time once it's soft-deleted. Any other type, a plain `time.Time` included, is a schema error, as is a [codec](field-codecs.md) on the field: a plain `time.Time` would insert its zero value instead of NULL, so every new row would read as deleted.

```go
import "database/sql"

type Post struct {
	ID        int64
	Title     string
	Slug      string       `orm:"slug,unique"`
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}

func (Post) TableName() string { return "posts" }
```

A field of type `gorm.DeletedAt`, the one in an embedded `gorm.Model` included, needs no tag: its type opts the model in. LiteORM knows the type by its name and doesn't depend on gorm. `softdelete:false` on the field, `softDelete:false` in a gorm tag, makes it an ordinary column, so that `Delete` removes the row.

These are schema errors, because it isn't clear what a delete should do:

- two soft-delete columns in one model;
- a `gorm.DeletedAt` with a `zeroValue:` in its tag, which marks live rows with a time instead of `NULL`;
- another type that changes gorm's queries or deletes, through a `QueryClauses` or `DeleteClauses` method, such as the numeric `DeletedAt` of `gorm.io/plugin/soft_delete`. With `softdelete:false` it is an ordinary column, and the conditions on it are yours to write. The same goes for a type that changes gorm's updates or inserts, through `UpdateClauses` or `CreateClauses`, such as the [version of `gorm.io/plugin/optimisticlock`](from-gorm.md#whats-different-and-why).

In JSON a `*time.Time` is `null` or the time, while a `sql.NullTime` is an object with the fields `Time` and `Valid`, so prefer the pointer in a model you marshal.

That single field changes the behavior of `Delete`, of every read on the model's repository, and of every eager load that targets the model.

## Deleting and the default scope

`Delete` on a soft-delete model issues an `UPDATE` that stamps the timestamp column — it does not remove the row — and sets the struct's soft-delete field to the same deletion time, so the value you hold reads as deleted and the `AfterDelete` hook sees the stamp. By default, reads then exclude that row: `Find`, `Get`, and the repository's other reads only see rows whose delete timestamp is null. Relation reads do the same: when the model is the target of a relation, `orm.Load`, `orm.LoadPath`, and an `AssociationOf` handle's `Count` skip its soft-deleted rows, and `orm.LoadIncludeDeleted()` includes them in a load. A repository's scope doesn't carry into a load: comments loaded for posts read through `posts.IncludeDeleted()` still skip deleted comments unless you pass `orm.LoadIncludeDeleted()`. The `AssociationOf` writes act on links rather than live rows, so `Clear`, `Detach` and `Replace` detach soft-deleted children too.

```go
posts := orm.NewRepo[Post](db)

posts.Delete(ctx, &p) // sets deleted_at = now, in the row and in p; the row stays in the table

live, _ := posts.Find(ctx)      // excludes p
_, err := posts.Get(ctx, p.ID)  // → liteorm.ErrNoRows
```

### Deleting by condition

`DeleteMatching` soft-deletes every live row that matches the view's conditions, in one statement, and returns how many it deleted. It stamps what `Delete` stamps: the soft-delete column and any `autoupdatetime` field. A row that is deleted already keeps its deletion time.

```go
n, err := posts.Filter(query.Col[int64]("author_id").Eq(id)).DeleteMatching(ctx)
```

No row is loaded, so no [hooks](hooks.md) run. On a model without a soft-delete column it removes the rows for good. `query.Delete` always does, on a soft-delete model too: use it to purge, as in `query.Delete[Post](db).Where("deleted_at < ?", cutoff).Exec(ctx)`. That is also why a view with `IncludeDeleted()` or `OnlyDeleted()` of a soft-delete model is an error here.

## Tri-state scopes

Reads run under one of three scopes. The default excludes deleted rows; two repository views opt into the others. Each returns a new repository view and leaves the original untouched, so you scope per query rather than mutating shared state.

| I want… | Use |
| --- | --- |
| only live rows (the default) | `posts` |
| live and deleted rows together | `posts.IncludeDeleted()` |
| deleted rows only | `posts.OnlyDeleted()` |

```go
live, _ := posts.Find(ctx)                   // live only
withDel, _ := posts.IncludeDeleted().Find(ctx) // live + deleted
onlyDel, _ := posts.OnlyDeleted().Find(ctx)    // deleted only
```

The scopes belong to the repository. The [`query`](query.md) front-end applies none: `query.Select[Post](db)` returns deleted rows with the live ones, unless you add `Filter(query.Col[time.Time]("deleted_at").IsNull())`.

On a model without a soft-delete column `IncludeDeleted()` changes nothing, and every call on a view with `OnlyDeleted()` is an error: such a model has no deleted rows, and a view that returned all of them would hand live rows to code that purges.

Naming the scope explicitly — rather than burying it in a flag or a double negative — keeps the intent of each read obvious at the call site.

## Permanently removing a row: ForceDelete

When you genuinely want the row gone, `ForceDelete` issues a hard `DELETE` even on a soft-delete model. Use it to purge a row that's already soft-deleted, or to bypass the soft-delete behavior outright:

```go
posts.Delete(ctx, &p)      // soft delete: sets deleted_at
posts.ForceDelete(ctx, &p) // hard delete: removes the row for good
```

Both paths fire the `BeforeDelete` / `AfterDelete` [hooks](hooks.md).

## Bringing a row back: Restore

`Restore` is the symmetric partner to `Delete` — it clears the `deleted_at` timestamp, in the row and in the struct, returning a soft-deleted row to the live set. It reaches the row by primary key regardless of the delete scope (so it works on an already-deleted row), fires the update [hooks](hooks.md) (`BeforeSave`/`BeforeUpdate`, then `AfterUpdate`/`AfterSave`), and returns `liteorm.ErrNoRows` if no row matches. The `Where`, `Filter` and `Scopes` of a view [confine it](scopes.md#writes-stay-in-the-view), as they do `Delete` and `ForceDelete`. Like a soft `Delete`, it is an `UPDATE`, so it stamps an `autoupdatetime` field in the same statement:

```go
posts.Delete(ctx, &p)  // soft delete
posts.Restore(ctx, &p) // un-delete: deleted_at back to NULL, row live again
```

## Foreign keys see no delete

To the database a soft delete is an `UPDATE` of a time column, so a [foreign key](indexes-constraints.md#what-happens-to-the-referring-rows) to the row neither refuses it nor does what its `ondelete:` says: the referring rows stay as they are, and refer to a row that reads leave out. Soft-delete them in the same transaction if they should go too, for which `DeleteMatching` is made:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if _, err := orm.NewRepo[Comment](tx).Filter(query.Col[int64]("post_id").Eq(p.ID)).DeleteMatching(ctx); err != nil {
		return err
	}
	return orm.NewRepo[Post](tx).Delete(ctx, &p)
})
```

`ForceDelete`, and a delete on a model without the column, removes the row, and the constraint applies: with `cascade` the referring rows go for good, those with a soft-delete column too.

## Unique columns are freed on soft delete

A soft-deleted row would normally keep occupying any `unique` column — so you couldn't reuse, say, a slug or an email belonging to a deleted record. LiteORM avoids this: `AutoMigrate` builds the unique index *scoped to live rows*:

- SQLite, Postgres and SQL Server get a partial unique index, `... WHERE deleted_at IS NULL`;
- MySQL 8.0.13 and later, which has no partial indexes, gets an equivalent functional unique index whose key is `NULL` (and so drops out of the uniqueness check) for soft-deleted rows.

The effect is the same on all of them — once a row is soft-deleted, its unique value is released and a new live row can take it. This applies to every unique index of the model, `unique` and `uniqueindex`, composite ones included, except one that [asks for the deleted rows](#keeping-the-value-of-a-deleted-row-taken).

```go
posts.Delete(ctx, &p) // p had slug "iterators-are-nice"

// The slug is free again — this Create succeeds.
reuse := Post{Title: "Iterators are nice", Slug: "iterators-are-nice"}
err := posts.Create(ctx, &reuse)
```

An `Upsert` on such a unique column (or on the exact columns of a composite `uniqueindex`) targets the same live rows: it updates the live row holding the value, and when only a soft-deleted row holds it, it inserts a new live row and leaves the deleted one alone. On SQLite and Postgres it renders the conflict target as `ON CONFLICT (slug) WHERE deleted_at IS NULL`, the form those databases need to match a partial index; on SQL Server the `MERGE` matches live rows only. A row you upsert with its soft-delete field set is a deleted one, so it conflicts with none of them and is inserted. See [upsert](query-writing.md#upsert).

```go
err := posts.Upsert(ctx, &Post{Title: "Iterators, revisited", Slug: "iterators-are-nice"}, query.OnConflict("slug").DoUpdate("title"))
```

This behavior comes from how `AutoMigrate` emits the index, so models you migrate with it get the fix automatically. See [migrations](migrations.md) for more on how schema is created and kept in sync.

A table whose unique index predates soft delete — created before the model gained its `softdelete` column, or by another tool — keeps that **full** unique index: `AutoMigrate` doesn't add a second unique index on the same columns or, unless asked, drop the old one. On such a table a soft-deleted value is not reusable. `AutoMigrate` logs a warning that says so, `orm.WithReplaceChangedIndexes()` makes it replace the full index with the one over live rows, and `orm.GenerateMigration` emits the same `DROP INDEX` + `CREATE UNIQUE INDEX ... WHERE deleted_at IS NULL` for review; see [changed indexes](migrations.md#changed-indexes).

### Keeping the value of a deleted row taken

Some programs want the opposite: a deleted row that may be restored has to keep its slug, and `Restore` must never fail because someone took it. End a `uniqueindex` option with `includedeleted` and the index covers the deleted rows too, a plain unique index on every backend:

```go
type Post struct {
	ID        int64
	Slug      string       `orm:"slug,uniqueindex::includedeleted"` // ux_posts_slug
	Site      int64        `orm:"site,uniqueindex:ux_posts_path:1:includedeleted"`
	Path      string       `orm:"path,uniqueindex:ux_posts_path:2"`
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}
```

It is the last part of the option, after the name, the priority, the direction, the place of `NULL`s and the length; an unnamed index has nothing between the colons. In a composite index one field with it is enough. In a gorm tag it is an option of the index, `gorm:"uniqueIndex:idx_slug,includeDeleted"`. On a model without a soft-delete column it changes nothing, so a struct embedded in several models may carry it.

Creating a row with a deleted row's value now fails with `ErrUnique`. An `Upsert` on the index's columns finds the deleted row and updates it: with the default update list it writes `deleted_at` like every other column, so the row is live again, while `DoUpdate("title")` changes the title and leaves the row deleted.

A full unique index that is already there, made by gorm or by hand, satisfies such a model, and nothing is reported or replaced. On a table that has the index over live rows, adding `includedeleted` makes it a [changed index](migrations.md#changed-indexes). Replacing it fails while a deleted row and another row share a value.

### MariaDB and MySQL before 8.0.13: a soft-deleted value can't be reused

MariaDB and MySQL servers older than 8.0.13 have neither partial nor functional indexes, so a unique index can't be limited to live rows. There, a soft-delete model's `unique` (or `uniqueindex`) column gets a **plain unique index over all rows**, and **a soft-deleted row's value can't be reused**: creating a new row with it fails with `ErrUnique`, as it would on a model without soft delete, and an `Upsert` on that column updates the soft-deleted row, which stays deleted unless the update writes `deleted_at`, as the default update list does. This is what [`includedeleted`](#keeping-the-value-of-a-deleted-row-taken) asks for on every backend. To free a value, hard-delete the old row with `ForceDelete`, or change the unique column when you soft-delete it (for example, append the row's id). A `where:` index predicate is an error on these servers.

`mysql.Open` detects the server (and, logging a warning, assumes it has no functional indexes if it can't tell), so the same model gets a live-rows unique index on MySQL 8.0.13+ and a plain one on MariaDB, with no change to the model; a database moved from one to the other is reported by `orm.Diff` as having a superseded unique index. LiteORM doesn't emulate the partial index with a generated column (one holding the value only for live rows, with a unique index on it): that column would be one the model doesn't declare, on every such table, seen by every column diff and `SELECT *`.

## The soft-delete column is indexed

Every default read filters on the soft-delete column (`deleted_at IS NULL`), so `AutoMigrate` gives a soft-delete model a plain index on it, `ix_<table>_<column>` (`idx_<table>_<column>` under `orm.UseNamingStrategy(orm.GormNaming)`). A field that already declares a single-column index on that column (a `DeletedAt` tagged `index`, for instance) keeps its own, and because existing indexes are [matched by definition](indexes-constraints.md#existing-indexes-are-matched-by-definition), an existing equivalent index under any name is adopted rather than duplicated.

On a database whose soft-delete tables lack such an index, the next `AutoMigrate` builds one for every soft-delete table. That is an index build at startup, which can take noticeable time (and, on some backends, block writes) on a large table. To control when it happens, create the index ahead of time in a migration — `CREATE INDEX ix_posts_deleted_at ON posts (deleted_at)`, using your backend's online index option if it has one — and `AutoMigrate` will find it and add nothing.

## Where to next

- [The orm front-end](orm.md) — the repository and its CRUD.
- [Hooks](hooks.md) — `BeforeDelete` / `AfterDelete` fire on soft and hard deletes.
- [Migrations](migrations.md) — how the partial unique index is created.
- [Indexes & constraints](indexes-constraints.md) — how existing indexes are matched and superseded ones reported.
