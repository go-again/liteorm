# CRUD with the Repo

`orm.NewRepo[T]` gives you a typed repository over a model: the read and write verbs for one table, with lifecycle [hooks](hooks.md), auto timestamps, and the [soft-delete](soft-delete.md) scope handled for you. This page is the tour of those verbs — for the model structs themselves see [declaring models](declaring-models.md), and for reusable read filters see [scopes](scopes.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Constructing a Repo

`orm.NewRepo[T](sess)` takes a session — a `*liteorm.DB` or a transaction — and returns a `*orm.Repo[T]`. Building one is cheap and does no I/O, so make one per request or reuse a package-level value; either way it runs against whatever session you pass in.

```go
posts := orm.NewRepo[Post](db)
```

## The core verbs

```go
// Create: fires Before/AfterCreate hooks, stamps auto timestamps, reads the
// generated primary key back into v, and the columns the database computes where
// it returns the row.
p := Post{AuthorID: ada.ID, Title: "Generics in Go"}
err := posts.Create(ctx, &p)
fmt.Println(p.ID, p.CreatedAt)

// Get by primary key (→ liteorm.ErrNoRows when absent, soft-deleted, or outside
// the Repo view's Where/Filter/Scopes; the view's OrderBy/Limit/Offset don't
// apply). For a composite key, pass one value per column in declaration order:
// Get(ctx, a, b).
got, err := posts.Get(ctx, p.ID)

// GetMany: fetch many rows by a list of primary keys in one query (single-PK).
some, err := posts.GetMany(ctx, id1, id2, id3)

// Find: all rows in the current scope (soft-deleted rows excluded by default).
all, err := posts.Find(ctx)

// Update non-key columns; fires Before/AfterUpdate, bumps autoupdatetime.
p.Views = 42
err = posts.Update(ctx, &p)

// Delete: a soft delete when the model has a softdelete column, else a hard
// delete. Always scoped by primary key. Fires Before/AfterDelete.
err = posts.Delete(ctx, &p)

// DeleteMatching: the same for every row the conditions match, in one statement
// and without hooks. Returns how many.
n, err := posts.Where("author_id = ?", id).DeleteMatching(ctx)
```

`DeleteMatching` takes conditions only (`Where`, `Filter`, `Scopes`). Without any, or with ones that match every row, it is refused with `query.ErrUnfilteredWrite`; `Where("1 = 1")` deletes every row on purpose. An order, a limit, `Only` or `Omit` on the view is an error. See [deleting by condition](soft-delete.md#deleting-by-condition).

A keyed `Update` or `Delete` that matches no row — a primary key that isn't there, a soft-deleted row that's out of the current scope, or a row that the view's `Where`, `Filter` or `Scopes` [leave out](scopes.md#writes-stay-in-the-view) — returns `liteorm.ErrNoRows` rather than silently succeeding, so a no-op write is something you can detect (and the After hook does not fire). The struct then keeps the values that the Before hook and the update time stamp gave it. To reach a soft-deleted row on purpose, scope in with `IncludeDeleted()` first. An `Update` with no column to write — a model made only of primary-key columns, such as a hand-written junction row, or a `Only`/`Omit` that leaves no updatable column — writes nothing: it succeeds, firing both hooks, when the row exists, and returns `liteorm.ErrNoRows` when it doesn't, so saving such a row a second time is a no-op.

## Save, Upsert, and find-or-create

On top of the core verbs the Repo carries the ergonomic write helpers you reach for most, each composed from the hook-firing primitives above:

```go
// Save: insert when any primary-key part is zero; otherwise update the row with
// that key, inserting instead when a caller-assigned key matches no row.
err := posts.Save(ctx, &p)

// Upsert: INSERT ... ON CONFLICT DO UPDATE in one statement. Name the conflict
// column(s) and which columns to update (by default all but the key and the created time).
// Use .DoNothing() instead to ignore a conflicting row (portable INSERT OR IGNORE).
err = posts.Upsert(ctx, &p, query.OnConflict("slug").DoUpdate("title", "body"))

// Set assigns another value than the one v holds, here the stored one plus v's.
views := query.Col[int64]("views")
err = posts.Upsert(ctx, &p, query.OnConflict("slug").Set(views.ToRaw("? + ?", views, views.Proposed())))

// CreateIfAbsent: insert p unless a row with its slug is there, and say which it was.
created, err := posts.CreateIfAbsent(ctx, &p, "slug")

// FirstOrCreate: load the first row matching the conditions, or insert v if none
// exists. created reports which path it took; the conditions are the lookup, v
// supplies the new row.
created, err = posts.FirstOrCreate(ctx, &p, query.Col[string]("slug").Eq("hello"))

// FirstOrInit: the non-persisting sibling — load the match, or leave v as the
// defaults you set and write nothing. found reports whether a row was loaded.
found, err := posts.FirstOrInit(ctx, &p, query.Col[string]("slug").Eq("hello"))
```

`Save` fires the hooks of the write it runs, create or update, never both. A set key that matches no row is inserted when an insert writes the key: a caller-assigned one (a composite key, or one tagged `noauto`), and an auto-increment one [tagged `omitzero` or of a gorm-tagged model](conventions.md#setting-the-key-of-a-new-row). Any other auto-increment key that matches no row is `liteorm.ErrNoRows`, since only the database assigns it. A soft-deleted row with the key is `liteorm.ErrNoRows` too, and so is one that the view's conditions leave out: `Save` never inserts beside a row that exists.

To know which write it is, `Save` looks for the row of a key that an insert writes first. When several callers save the same new key at once, each may find nothing, and then one inserts the row and the others get `ErrUnique`. Use `Upsert(ctx, &v, query.OnConflict("id"))` for such a row: it is one statement, and the last caller's values stay.

`Upsert` writes the same columns `Create` does: the writable fields, narrowed by `Only`/`Omit`, never a `readonly` field, and the auto-increment key only when it is [set and `omitzero`](conventions.md#setting-the-key-of-a-new-row). Without `DoUpdate`, a conflict updates every written column except the conflict columns, the primary key, any create-only column (gorm `<-:create`) and any `autocreatetime` column, so the row keeps the time it was created; a `DoUpdate` column that isn't written, is an auto-increment key, or is create-only, is an error. An `autoincrement` column [outside the key](conventions.md#a-counter-outside-the-key) that isn't set keeps the row's number. [`Set`](query-writing.md#upsert) changes a column from an expression over the stored row and the one you pass. With it, only the columns it assigns and those of `DoUpdate` change, whatever `Only` and `Omit` say, so name an `autoupdatetime` column in `DoUpdate` to stamp it too. A conflict that updates such a column stores the current time, not the time `v` holds ([stamping rules](declaring-models.md#timestamp-stamping)).

[`Filter`](query-writing.md#update-the-row-only-on-a-condition) updates the existing row only when it meets conditions, on every backend but MySQL and MariaDB. When it doesn't, `Upsert` returns `liteorm.ErrNoRows` and nothing is written: the After hooks don't run and a search index stays as it is, while `v` keeps its key and what the Before hooks and the time stamps set. `UpsertMany` takes no `Filter`.

An `Upsert` or `UpsertMany` that can update a row is an error on a view with conditions, `posts.Where("author_id = ?", 1).Upsert(…)`, since the row it finds by the conflict columns could be one outside them. With `.DoNothing()` it only inserts, and works on any view: see [writes stay in the view](scopes.md#writes-stay-in-the-view).

When the conflict is on another unique column than the key, the row keeps its own key, so the rows that refer to it still do. A key the database assigns never changes: naming it in `DoUpdate` is an error, and it is read back into `v`. A key you assign yourself changes when you name it in `DoUpdate`. It isn't read back otherwise: `v` keeps the key it came with, so read the row by the conflict columns when you need its key. A model with nothing to update beside its key and the conflict columns is an error; use `.DoNothing()` there.

`CreateIfAbsent` answers the question that an `Upsert` with `DoNothing` leaves open: was the row new? It is one statement, so when two requests store the same row at once, exactly one is told `true`. The other waits for the first one's transaction to end, and stores its own row if that was rolled back. `FirstOrCreate` can't promise that: both callers may find nothing, and then the second insert fails with `ErrUnique`.

Inserts at the same time can end in a deadlock, on SQL Server also when they store different rows in a small table, which it reads whole to look for a conflict. On a `*liteorm.DB` `CreateIfAbsent` and `Upsert`, and the query repository's `InsertIfAbsent` and `Upsert`, run the insert that the database gave up for it again, a few times, and no hook runs twice. It takes as long as the server needs to notice a deadlock, a few seconds on SQL Server. So do `CreateManyIfAbsent` and `InsertManyIfAbsent` when the rows fit in one statement; the other batch forms don't. Inside a transaction the database has undone more than this insert, so there the error is `liteorm.ErrDeadlock`, for [`liteorm.TransactionRetry`](transactions.md#retrying-on-contention) around the whole transaction.

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	created, err := orm.NewRepo[Consent](tx).CreateIfAbsent(ctx, &Consent{UserID: user, ClientID: client}, "user_id", "client_id")
	if err != nil {
		return err
	}
	// The row is there now, whoever stored it.
	consent, err := query.Select[Consent](tx).Where("user_id = ? AND client_id = ?", user, client).ForUpdate().First(ctx)
	if err != nil {
		return err
	}
	…
})
```

- **The columns** are those of the primary key or of a unique index. `NULL` equals nothing, as in the index itself. A conflict isn't an error, so on Postgres the transaction stays usable.
- **When the row is there**, it isn't read or changed. `v` keeps its key, and the times and other values that the `Before` hooks and stamps set. The `After` hooks and a vector's search index run for a stored row only. Read the row when you need it, and in a MySQL transaction read it with a lock, as above: a plain read there sees the database as it was at the transaction's first read, maybe without the row.
- **A conflict on another unique column** is `ErrUnique` on SQLite, Postgres and SQL Server. MySQL and MariaDB can't name a constraint, so there it is `false` too. Without columns every unique constraint counts; SQL Server needs them and returns an error.
- **A soft-deleted row** counts as there, unless the columns are those of a [unique index over live rows](soft-delete.md#unique-columns-are-freed-on-soft-delete).

`query.Repo` has the same without hooks and stamps as [`InsertIfAbsent`](query-writing.md#upsert). For many rows there is [`CreateManyIfAbsent`](#batches-createmany-and-findinbatches).

An insert writes the model's own row only. When a relation field holds values it would leave out (a non-empty has-many, has-one or many-to-many, or a belongs-to struct whose foreign key is zero), `Create`, `CreateIfAbsent`, `Upsert`, `CreateMany`, `CreateManyIfAbsent`, `UpsertMany`, and `Save` and `FirstOrCreate` when they insert, return an error that names the field, before any SQL. `CreateWithRelations` inserts a new row together with the rows in its has-many, has-one and many-to-many fields, in one transaction; see [creating a row with its related rows](associations.md#creating-a-row-with-its-related-rows). Or create the related rows yourself and pass the field to `Omit`.

A field with a `default:` in a gorm tag, or with `default:` and `omitzero` in an `orm` tag, stores its default when an insert finds it zero, and holds the stored value afterward; see [zero values and defaults](declaring-models.md#zero-values-and-defaults).

## Partial writes: UpdateOnly, Only, Omit

`UpdateOnly` writes only the columns you name (matched by column or Go field name) — it is `Only(cols...).Update` — and naming none is an error, for `Only` too, so that a list of columns that turned out empty doesn't write the whole row. `Only` and `Omit` return a scoped Repo *view* that narrows which columns any write touches, so one struct can drive a partial write without zeroing the columns you leave out. They scope writes only: a read through the view still loads every column; to load fewer columns, project the read with `query.Select[T](sess).Project(...)`:

```go
// write only the named columns
err = posts.UpdateOnly(ctx, &p, "title", "body")

// only title and body are written; everything else on the row is left as-is
err = posts.Only("title", "body").Update(ctx, &p)

// write every writable column except internal_notes
err = posts.Omit("internal_notes").Update(ctx, &p)
```

A name passed to `UpdateOnly`, `Only` or `Omit` that matches no field or column of the model is an error from the write, naming the token (`Omit` also takes the name of a relation field), so a typo never silently widens or narrows a write. An update is always keyed by the full primary key, whatever the scope names. Auto timestamps are stamped on the struct either way, but the scope decides which columns are written: under `Only` only the named columns are written, so an `autoupdatetime` column is written only when you name it, while an insert always writes a caller-assigned key; under `Omit` everything else is written. The soft-delete scope still applies, so a keyed `Save`/`UpdateOnly` that reaches a soft-deleted row returns `liteorm.ErrNoRows` rather than silently resurrecting it.

## Batches: CreateMany and FindInBatches

For bulk writes, `CreateMany` inserts many rows in chunks of `N` — one multi-row `INSERT` per chunk — firing per-row hooks and, where the dialect has `RETURNING`/`OUTPUT`, reading generated keys back into each element (MySQL and MariaDB report only the first key of a statement and don't promise the rest to follow it, so there the keys stay zero: `Create` the rows one by one in a transaction when you need them). A batch that mixes set and zero keys of an [`omitzero` key](conventions.md#setting-the-key-of-a-new-row) takes a statement for each run of rows of one kind. A model whose only column is its auto-increment key has nothing to write unless the key is set and `omitzero`, so `Create` inserts a row of column defaults (`INSERT INTO t DEFAULT VALUES`, `() VALUES ()` on MySQL) and reads the key back, and `CreateMany` inserts such rows one statement each. Whatever `N` you pass, a chunk is capped by the values one statement binds, 900 on SQLite, 10,000 on Postgres and MySQL and 2,000 on SQL Server, divided by the number of written columns (and at 1,000 rows on SQL Server); an `N` of zero or less means one chunk up to that cap:

```go
err := posts.CreateMany(ctx, []*Post{&p1, &p2, &p3}, 100)
```

`CreateMany` is all or nothing. On a `*liteorm.DB`, when the slice takes more than one statement (or the model has a hook-synced [vector index](sqlite-search.md#how-writes-stay-in-sync)), every chunk runs in one transaction: an error from a hook or from the database rolls back the chunks already inserted, so none of the rows is written, and each element's generated key is reset to what it was before the call. The hooks still run per row, inside that transaction, with `ev.Sess` set to it, so a hook's own writes roll back too. A single chunk is one statement, atomic by itself; as with `Create`, an `After*` hook error is returned after its rows are written. Inside your own transaction the chunks run on that transaction, and your commit or rollback decides.

`UpsertMany` is the same for [upserts](#save-upsert-and-find-or-create): it takes the `OnConflict` spec after the chunk size, and with `.DoNothing()` it skips the rows that exist. It fires the create hooks and stamps the times of every element, but reads no generated keys or defaults back, since the rows a statement returns don't say which element each belongs to; use `Upsert` per row when you need them. (A model with a hook-synced vector index is upserted row by row and gets its keys.) No two elements may have the same values in the conflict columns, which Postgres and SQL Server refuse in one statement:

```go
err := posts.UpsertMany(ctx, ps, 100, query.OnConflict("slug").DoUpdate("title", "body"))
```

`CreateManyIfAbsent` skips the rows that exist and returns how many it stored:

```go
stored, err := posts.CreateManyIfAbsent(ctx, ps, 100, "slug")
```

The columns are as for [`CreateIfAbsent`](#save-upsert-and-find-or-create), and so are the hooks: `Before*` for every element, `After*` for the stored ones alone. A statement for many rows doesn't say which it stored, so a model with an `After*` hook of the create set, or with a hook-synced vector index, is inserted row by row, and only then do the stored elements get their generated keys. Of several elements with the same values in the columns the first is stored; SQL Server refuses them in one statement.

For a large result set you don't want to hold in memory, `FindInBatches` walks the table in keyset-ordered chunks, calling your function once per batch. It honors the current scopes and the soft-delete filter and requires a single-column primary key. It imposes its own primary-key order, so a view's `OrderBy` does not apply, and it pages the scan as a whole: a view's `Offset(n)` skips the first `n` matching rows once, and its `Limit(n)` caps the total number of rows handed to your function across all batches (`Limit(0)` hands none). It stops when the rows or the limit run out, or your function returns an error. Your function may change the batch, by sorting it for one; that doesn't affect which rows come next:

```go
err := posts.Where("views > ?", 0).FindInBatches(ctx, 500, func(batch []Post) error {
	for i := range batch {
		// process batch[i] …
	}
	return nil
})
```

For row-at-a-time streaming instead, range over `query.Select[Post](db).Iter(ctx)` — an `iter.Seq2[Post, error]`.

## Filtered reads

`Find` isn't all-or-nothing. The Repo carries a thin read surface — `Where`, `Filter`, `OrderBy`, `Limit`, `Offset` — that composes onto the query builder, plus the finishers `First`, `Count`, and `Exists`. Each returns a Repo view, so you chain them and the soft-delete scope still applies underneath. The conditions of a view confine its [writes by key](scopes.md#writes-stay-in-the-view) too. The key lookups `Get`, `GetMany`, `FirstOrCreate`, and `FirstOrInit` honor the same view, so a row the view filters out is not found. `FirstOrCreate` then inserts `v` as given — the view's filters aren't copied into it — so on a scoped view, set the fields the scope filters on yourself, or the new row can land outside the view:

```go
recent, _ := posts.Where("views > ?", 100).OrderBy(query.Desc(query.Col[time.Time]("created_at"))).Limit(10).Find(ctx)
top, _    := posts.OrderBy(query.Desc(query.Col[int64]("views"))).First(ctx)
n, _      := posts.Where("author_id = ?", ada.ID).Count(ctx)
exists, _ := posts.Filter(query.Col[string]("slug").Eq("hello")).Exists(ctx)
```

`Where` takes a raw fragment with `?` placeholders, and [a slice after `IN`](query-raw.md#a-list-after-in), as in `Where("id IN ?", ids)`; `Filter` takes typed `query.Col[V]` predicates. `OrderBy` takes the builder's order terms: `query.Asc` and `query.Desc` check the column against the model, quote it and put [NULLs in the same place on every backend](query-reading.md#where-nulls-sort), and `query.RawOrderTerm` passes a raw fragment through. When you need joins, unions, projections, or grouping, build a `query.Select[T]` on the same session directly — the Repo *composes* the [query](query.md) builder rather than forking it. For filters you reuse, package them as [scopes](scopes.md).

`Preload` returns a view whose reads bring [relations](associations.md#loading-relations-with-the-read) along: `posts.Preload("Author").Preload("Tags").Get(ctx, id)`.

## Where to next

- [Scopes](scopes.md) — package and compose the filters above.
- [Soft delete](soft-delete.md) — `IncludeDeleted`, `OnlyDeleted`, `ForceDelete`, `Restore`.
- [Hooks](hooks.md) — the lifecycle callbacks Create/Update/Delete fire.
- [Associations](associations.md) — loading and writing relations.
- [Declaring models](declaring-models.md) — the structs these verbs operate on.
