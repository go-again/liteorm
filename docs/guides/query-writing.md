# Writing data

The [query builder](query.md) writes rows two ways: a typed `Repo[T]` for the common single-row CRUD keyed by primary key, `Update[T]` / `Delete[T]` builders for writing *many* rows by condition, and `InsertFrom[T]` for inserting the rows of a query. This page uses the `Product` model from the [hub](query.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## The Repo: single-row CRUD

`query.NewRepo[T](sess)` is a typed repository wrapping the common write paths and primary-key lookups. It requires a primary key on `T` for the keyed operations.

```go
repo := query.NewRepo[Product](db)

// Insert one; the generated primary key is read back into v in place.
p := Product{Name: "Desk Lamp", Category: "home", Price: 24, Stock: 18, Active: true}
err := repo.Insert(ctx, &p)
fmt.Println(p.ID) // populated

// Lookup by primary key (→ liteorm.ErrNoRows when absent).
got, err := repo.Get(ctx, p.ID)

// Find by predicates (same predicates as the builder).
cheapBooks, err := repo.Find(ctx,
	query.Col[string]("category").Eq("books"),
	query.Col[float64]("price").Lt(40),
)

// Update the updatable columns of the row identified by its primary key.
p.Price = 19.99
err = repo.Update(ctx, &p)

// Delete by primary key.
err = repo.Delete(ctx, p.ID)
```

A single integer primary key is assigned by the database: `Insert`, `InsertMany` and `Upsert` leave it out, whatever value the field holds, unless the field is tagged `noauto` (`orm:"id,pk,noauto"`), which makes the key yours to set. A key tagged `omitzero`, and the key of a gorm-tagged model, is [written when it is set](conventions.md#setting-the-key-of-a-new-row). A zero value of another field tagged `omitzero`, or with a `default:` in a gorm tag, is [stored as the column's default](declaring-models.md#zero-values-and-defaults), and the struct gets it. `Insert` reads the generated key back via `RETURNING` where the dialect has it, else `LastInsertId`. An `Upsert` that updates the conflicting row reads back that row's key; one that does nothing leaves the model's key as it was, and so, on MySQL only, does one that writes the values the row already holds. The Repo honors each field's [read and write permissions](declaring-models.md): `Insert`, `InsertMany` and `Upsert` leave out a field that is not creatable (`readonly`, gorm `->`, `<-:false` or `<-:update`), so the database fills it with its default, and `Update` leaves out one that is not updatable (`readonly`, gorm `->`, `<-:false` or `<-:create`) and every primary-key column, since the key identifies the row and is never rewritten. `Insert` writes each part of a composite key. An `autoincrement` column that is only a part of the key, or [outside it](conventions.md#a-counter-outside-the-key), is written when it is set and generated otherwise, and `Update` leaves it as it is when it isn't set, or always on SQL Server. `Insert`, `Upsert` and `Update` return an error for a nil `*T`. `Update` and `Delete` return `liteorm.ErrNoRows` when no row has the key; an `Update` that rewrites a row with its current values matched that row and succeeds. The `Update[T]` builder below sets exactly the columns you name. `Get` and `Delete` also take one value per key column for a composite key, in declaration order — `repo.Get(ctx, tenantID, code)`.

## Bulk insert

`InsertMany(ctx, vs)` inserts a slice in bulk rather than one round trip per row. You don't choose the path: the backend advertises a native bulk capability and `InsertMany` uses it when present.

- On Postgres, on a `*liteorm.DB`, it uses the native `COPY` protocol (pgx `CopyFrom`), streaming the rows over a dedicated framing rather than as `INSERT`s — the fastest way to load rows into Postgres. `COPY` needs the binary form of each value, so a table with a column of a type that pgx has none for, such as `money`, `timetz`, `pg_lsn`, a composite type or an array of an enum, gets multi-row `INSERT`s instead.
- Everywhere else, and inside a transaction (a `*liteorm.Tx`, Postgres included), it falls back to chunked multi-row `VALUES`: one `INSERT` per chunk, each as large as the dialect allows: at most 900 bound values on SQLite, 10,000 on Postgres and MySQL, and 2,000 on SQL Server, where a chunk also holds at most 1,000 rows.

It is all or nothing on a `*liteorm.DB`: when the rows take more than one `INSERT`, the chunks run in one transaction, so a failing chunk (a unique violation, say) leaves none of the rows behind. Inside your own transaction the chunks run in it, and you decide whether to commit.

It does not read primary keys back, nor the defaults that the server computes, so use `Insert` per row when you need each generated id. Constant [defaults](declaring-models.md#zero-values-and-defaults) are stored in the elements of the slice.

Rows that leave the same columns to the server go in together. When they differ, as rows with and without a value for a field tagged `omitzero,default:now()`, or with set and zero keys, each run of alike rows is an `INSERT` of its own, and Postgres's `COPY` isn't used: sort a large slice by that, or set the field in every row. The `orm` counterpart, with hooks and timestamps per row, is [`CreateMany`](crud.md#batches-createmany-and-findinbatches).

```go
err := repo.InsertMany(ctx, []Product{
	{Name: "Laptop Pro", Category: "electronics", Price: 1899, Stock: 7, Active: true},
	{Name: "USB Cable", Category: "electronics", Price: 9.99, Stock: 230, Active: true},
})
```

## Upsert

`Upsert(ctx, v, query.OnConflict("col"))` inserts `v` or, on a conflict with the named columns, updates the row. By default every inserted column that is neither a conflict column, nor a part of the primary key, nor an `autocreatetime` column, nor excluded from updates by its permissions is overwritten; chain `.DoUpdate(...)` to overwrite only specific columns (naming a key the database assigns, or a column whose field is not both creatable and updatable, is an error):

```go
restock := Product{Name: "USB Cable", Category: "electronics", Price: 8.49, Stock: 500, Active: true}
err := repo.Upsert(ctx, &restock, query.OnConflict("name").DoUpdate("stock", "price"))
```

To store something other than the proposed value, chain `.Set(...)` with the [assignments](#multi-row-update-and-delete) of a multi-row `Update`. In an expression, a column passed as an argument is the value of the existing row, and its `.Proposed()` the value the insert would have stored, so a counter adds up without any backend's own SQL for the two rows:

```go
hits := query.Col[int64]("hits")
err := repo.Upsert(ctx, &hour, query.OnConflict("day", "page").
	DoUpdate("seen_at").                              // the proposed value
	Set(hits.ToRaw("? + ?", hits, hits.Proposed()))) // the existing one plus the proposed one
```

Only the columns that `Set` and `DoUpdate` name change; naming one in both is an error, and so is assigning a column that updates don't write, by its permissions or as a key the database assigns. `Set` takes such a column when it is `Unvalidated`. `Inc` and `Dec` change the existing value by a fixed number. Pass the columns of an expression as arguments rather than writing their names into the text: a bare name is ambiguous on Postgres, and MySQL reads there the new value of a column set earlier in the list.

### Update the row only on a condition

Chain `.Filter(...)` with the conditions the existing row has to meet, typed predicates as in a `Select`. When it doesn't meet them, nothing is written, `v` keeps what it holds and `Upsert` returns `liteorm.ErrNoRows`; a row that was inserted or updated is `nil`. It renders as `DO UPDATE SET … WHERE …` on Postgres and SQLite and as `WHEN MATCHED AND … THEN UPDATE` on SQL Server:

```go
version := query.Col[int64]("version")
err := repo.Upsert(ctx, &doc, query.OnConflict("slug").
	DoUpdate("version", "body").
	Filter(query.RawPredicate("? < ?", version, version.Proposed()))) // only a newer version
if errors.Is(err, liteorm.ErrNoRows) {
	// the stored version is as new, and stays
}
```

A typed column is the one of the existing row, as it was before the upsert. Two rows are in scope here, so a name in the text of a `RawPredicate` that isn't qualified is ambiguous on Postgres and SQL Server: pass the columns as arguments, the column itself for the existing row and its `.Proposed()` for the one being inserted. In a subquery, `.Of("docs")`, with the upsert's own table, is the existing row.

The database tests the conditions and updates the row in one step, so of several callers only those whose conditions still hold get through. That needs an update that makes the conditions false: see [claiming an idempotency key](recipes.md#claim-an-idempotency-key).

After `ErrNoRows` a transaction goes on as usual (return another error than this one from its function, or it is rolled back), and the row that was met stays locked until the transaction ends, so you can read it there and nobody can delete it before:

| Backend | What is locked after a `Filter` that left the row alone |
| --- | --- |
| Postgres | the row, as by `SELECT … FOR UPDATE` |
| SQL Server | the row and its key, by the `HOLDLOCK` of the `MERGE` |
| SQLite | the database, for other writers |
| MySQL, MariaDB | — (no `Filter`) |

MySQL and MariaDB have no such condition: there `Filter` is an error that matches `liteorm.ErrUnsupported`, before anything runs. Use [two statements](recipes.md#claim-an-idempotency-key). `Filter` is also an error with `.DoNothing()`, without a condition or with conditions that every row meets (`query.ErrUnfilteredWrite`, as for a multi-row [`Update`](#multi-row-update-and-delete)), and in `UpsertMany`, which couldn't say which rows it left out: call `Upsert` for each, in one transaction.

### Deadlocks, and rows to skip

Upserts at the same time can end in a deadlock. On a `*liteorm.DB` a single `Upsert` [runs again](crud.md#save-upsert-and-find-or-create) after one; `UpsertMany`, and any upsert in a transaction, returns `liteorm.ErrDeadlock`.

To *ignore* a conflicting row instead of updating it — the typed form of `INSERT OR IGNORE`, and the canonical SQL `ON CONFLICT DO NOTHING` — chain `.DoNothing()`. It is portable: a no-op `ON DUPLICATE KEY UPDATE` on MySQL, a `MERGE` with no matched arm on SQL Server. A skipped insert returns no generated key. The spec records the choice in its `Action` field, `query.UpsertDoUpdate` (the default) or `query.UpsertDoNothing`; a spec built by hand with `UpsertDoNothing` and update columns is an error from `Upsert`.

```go
err := repo.Upsert(ctx, &seen, query.OnConflict("url").DoNothing()) // first writer wins; dups skipped
```

`InsertIfAbsent` does the same with one row and reports whether it stored it. It takes the conflict columns alone:

```go
inserted, err := repo.InsertIfAbsent(ctx, &seen, "url")
```

`InsertManyIfAbsent` takes a slice and returns how many of its rows it stored, also on a table with triggers:

```go
stored, err := repo.InsertManyIfAbsent(ctx, events, "source", "external_id")
```

It is all or nothing, as `InsertMany` is, and doesn't say which rows it stored. Of several rows with the same values in the conflict columns the first is stored; SQL Server refuses them.

Of several callers that insert the same row at the same time, one gets `true`, also when the table has triggers. MySQL and MariaDB don't count a skipped row differently from a stored one, so there the statement carries a mark, which LiteORM reads back; on a table with triggers that takes a second, small query on the same connection. The rules for the columns, and for a conflict on a column you didn't name, are those of the `orm` repository's [`CreateIfAbsent`](crud.md#save-upsert-and-find-or-create), and so is what happens after a deadlock.

On a [soft-delete](soft-delete.md) model, a unique column constrains only the rows that are not deleted: AutoMigrate gives it a partial unique index (a functional one on MySQL). An `Upsert` whose conflict columns are exactly the columns of such an index targets the live rows only: it renders `ON CONFLICT (cols) WHERE deleted_at IS NULL`, which SQLite and Postgres need to match a partial index, and on SQL Server it adds the same condition to the `MERGE` match. So it updates the live row with that value, and when only a soft-deleted row has it, a new live row goes in and the deleted one is left alone. MySQL's functional index already ignores deleted rows. An index declared with [`includedeleted`](soft-delete.md#keeping-the-value-of-a-deleted-row-taken) covers every row, so there a deleted row conflicts like any other and is updated. The soft-delete scope comes from the model's `orm` declaration, for `query.Repo` and the `orm` Repo alike.

A conflict column must be among the columns the upsert writes. One it leaves out, such as the key the database assigns, can never conflict, so naming it is an error on every backend: upsert on a natural unique key instead, or tag the key `noauto` when you assign it yourself. For a portable upsert, always name the conflict columns: SQL Server's `MERGE` needs at least one to match rows on. `Upsert` returns an error for a shape the backend can't express rather than sending invalid SQL.

`UpsertMany(ctx, vs, oc)` upserts a slice with multi-row statements, chunked as [`InsertMany`](#bulk-insert) chunks them and all or nothing in the same way. With `.DoNothing()` it is a bulk insert that skips the rows that exist; `InsertManyIfAbsent` also counts those it stores. It reads no primary keys back. No two rows of the slice may have the same values in the conflict columns: Postgres refuses to update a row twice in one statement and SQL Server to insert or update it twice, while SQLite and MySQL take such rows in turn. Add them up first:

```go
err := repo.UpsertMany(ctx, hours, query.OnConflict("day", "page").Set(hits.ToRaw("? + ?", hits, hits.Proposed())))
```

## Multi-row UPDATE and DELETE

The `Repo` writes one row by primary key; `query.Update[T]` and `query.Delete[T]` are the builders for writing *many* rows by condition. `Set` takes the assignments, `Where`/`Filter` scope the statement, and `Exec` returns the number of rows affected: the rows the statement matched, on every backend, including rows whose values it left unchanged. `query.Delete` removes the rows for good, also those of a [soft-delete](soft-delete.md) model; `DeleteMatching` of the `orm` repository [deletes them softly](soft-delete.md#deleting-by-condition). A WHERE-less write is **refused** (add `Where("1 = 1")` to affect every row on purpose), and so is one whose typed filters all match every row, such as an empty `query.And()` or `NotIn()` of an empty list, or whose `Where` or `RawPredicate` is only a column `NOT IN ?` of one; both refusals wrap `query.ErrUnfilteredWrite`, so `errors.Is(err, query.ErrUnfilteredWrite)` tells them apart from a database error.

```go
deactivated, err := query.Update[Product](db).
	Set(query.Col[bool]("active").To(false)).
	Filter(query.Col[int64]("stock").Eq(0)).
	Exec(ctx) // rows affected

discontinued, err := query.Delete[Product](db).
	Filter(query.Col[string]("category").Eq("legacy")).
	Exec(ctx)
```

An assignment comes from the same typed column token as a predicate, and one `Set` takes any number of them (repeated `Set` calls add up):

| Assignment | Sets the column to |
| --- | --- |
| `.To(v)` | the value `v`, of the column's `V`; a field with a [codec](field-codecs.md) stores it encoded, exactly as an insert does |
| `.ToNull()` | NULL |
| `.ToRaw("price * ?", 1.1)` | a raw SQL expression with `?` markers; neither the expression nor its arguments are checked. A column token as an argument, `total.ToRaw("? * ?", qty, price)`, is written as the column's quoted name and checked against the model |
| `.Inc(n)` / `.Dec(n)` | its value plus or minus `n`, computed in the database, so concurrent updates don't lose one another's change |

```go
_, err := query.Update[Product](db).
	Set(
		query.Col[int64]("stock").Inc(1), // stock = stock + 1, atomically
		query.Col[string]("note").ToNull(),
	).
	Filter(query.Col[int64]("id").Eq(id)).
	Exec(ctx)
```

Each assignment is checked against the model before any SQL runs: the column must be one that updates write, `V` must [fit the field's type](query-reading.md#the-value-type), `Inc` and `Dec` need a numeric field, and `ToNull` needs one that can hold NULL (a pointer, a `sql.Null*` or other `sql.Scanner` type, a slice, a map) and isn't in the primary key. `To` with a nil pointer or an invalid `sql.Null` follows the same rule.

A plain field, a `string` or a `time.Time`, takes `ToNull` in two cases, unless its column is `notnull`: on a handle with [`WithNullAsZero`](../reference/configuration.md#withnullaszero), which reads the NULL as the zero value, and when it is tagged [`default:null`](declaring-models.md#zero-values-and-defaults), so that an insert stores NULL in the column too. In any other case the model couldn't read the row back; `ToRaw("NULL")` writes the NULL anyway.

A primary key, and a field whose [permissions](declaring-models.md#read-and-write-permissions) exclude updates, are refused, so a multi-row update writes no column that `Repo.Update` wouldn't. To change one on purpose, such as a natural key, name it [`Unvalidated`](query-reading.md#waiving-column-validation): `query.Col[string]("code").Unvalidated().To("new")`. That skips every check of the column, and its field's codec too.

A column passed to `ToRaw` as an argument, and the one `Inc` and `Dec` change, is the value from before the statement, whatever the order of the assignments. MySQL and MariaDB run them one after another, so there LiteORM puts an expression that reads a column before the assignment of that column; two assignments that read each other's column, a swap, are an error matching `liteorm.ErrUnsupported` there. In the text of an expression a name means what the backend takes it for.

For a correlated DELETE, scope it with a subquery predicate (`InSubquery` / `Exists`) — portable across every dialect. See [joins & subqueries](query-joins.md).

## INSERT … SELECT

`query.InsertFrom[T](sess, source)` inserts one row into the table of `T` for each row that a query finds, in one statement, so no row travels to your program and back. `source` is any `Select`, of whatever model. This gives each active network its work item, and leaves alone the ones that have it:

```go
var (
	id         = query.Col[int64]("id") // of Network
	kind       = query.Col[string]("kind")
	resourceID = query.Col[int64]("resource_id")
	dueAt      = query.Col[time.Time]("due_at")
	seq        = query.Col[int64]("seq")
)

n, err := query.InsertFrom[Work](tx, query.Select[Network](tx).Filter(query.Col[bool]("active").Eq(true))).
	Set(
		kind.To("network"),             // a value
		resourceID.ToRaw("?", id),     // a column of the source
		dueAt.ToRaw("now()"),          // an expression of the database
		seq.To(0),
	).
	OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).
	Exec(ctx) // rows inserted, without those left out
```

```sql
INSERT INTO "work" ("kind", "resource_id", "due_at", "seq")
SELECT $1, "network"."id", now(), $2 FROM "network" WHERE "active" = $3
ON CONFLICT ("kind", "resource_id") DO NOTHING
```

`Set` takes the assignments of an update, and each names the column it fills, so nothing depends on the order of a column list:

- `To(v)` stores a value as an insert of a `T` stores the field, with its [codec](field-codecs.md). `To` and `ToNull` refuse a NULL that the model couldn't read, as in an update.
- `ToRaw` is an expression over a row of the source. Pass the source's columns as arguments: they are checked against the source's model and written with the name of its table or alias. A name in the text is sent as it is. With `GroupBy` on the source an aggregate works too: `total.ToRaw("sum(?)", amount)`.
- `Inc` and `Dec` are an error, since a new row has no value to change.

An unknown column, one named twice, and one that an insert doesn't write are errors before anything runs. The last kind is a field that isn't creatable and a key the database assigns; tag such a key [`omitzero`](conventions.md#setting-the-key-of-a-new-row) to copy keys, or name the column `Unvalidated`.

**A column you don't name gets the default of its table,** or NULL when it has none, and never Go's zero value. It is the default the table has that counts, which `AutoMigrate` creates from the tag; what [`omitzero` and `default:`](declaring-models.md#zero-values-and-defaults) say about a zero field plays no part, since there is no field to be zero. The other way round, a value you name is stored: `state.To("")` stores the empty string, also in a field that is tagged `omitzero`. The exception is an auto-increment column. MySQL and MariaDB replace a 0 for it by the next number, also when an expression gives it, and so they and SQLite do with a NULL from an expression, for which Postgres and SQL Server return `ErrNotNull`. `autocreatetime` and `autoupdatetime` columns aren't stamped, as with `query.Update`, so name them: `createdAt.To(time.Now())`. Left out, such a column is NULL, which a plain `time.Time` can't read, or the insert fails when the column is `notnull`.

**The source** can have filters, joins, groups, order, limit, common table expressions, a `FromSubquery` and [set operations](query-advanced.md), and it can read the table of `T` itself. It is built for the session you give `InsertFrom`. A few things differ from running it as a query of its own:

- The assignments replace its select list, so `Project` has no effect.
- `Distinct` and `DistinctOn` apply to the assigned values: `Select[Post](db).Distinct()` with `name.ToRaw("?", tag)` inserts each tag once. Give a fixed value with `To(5)` there: `ToRaw("?", 5)` is a type error on Postgres.
- With `Union`, `Intersect` or `Except` the arms keep their select lists, and the assignments read the columns of the result.
- As in every `Select`, soft-deleted rows are among the rows. Add `Filter(deletedAt.IsNull())` to leave them out.

**`OnConflict` with `DoNothing`** leaves out the rows whose conflict columns meet an existing row, or an earlier row of the same statement: of several rows of the source with one key the first goes in, by the order of the source when it has one. The conflict columns must be among those in `Set`. Without columns, `query.OnConflict().DoNothing()` leaves out a row that conflicts on any unique key, on every database but SQL Server, which needs a column. On MySQL and MariaDB a conflict on another unique key than the one you name leaves the row out as well. Several sessions can run the statement at the same time: each row is inserted by one of them, and only that one counts it. What happens after a deadlock is as for [`InsertIfAbsent`](#deadlocks-and-rows-to-skip).

**`OnConflict` that updates** works on the existing row as in an [`Upsert`](#upsert): `DoUpdate` names the columns that get the value the insert proposes, `Set` assigns others, and without either every column updates that an upsert would update by default. The columns of `DoUpdate` must be among those in the `Set` of the insert. In the assignments of the conflict a column is one of the existing row, and `Proposed()` the value from the insert; the source itself isn't in scope there.

```go
total, day := query.Col[int64]("total"), query.Col[string]("day")

n, err := query.InsertFrom[DailyTotal](db, query.Select[Sale](db).Filter(day.Eq(today)).GroupBy(day.Expr())).
	Set(day.ToRaw("?", day), total.ToRaw("sum(?)", query.Col[int64]("amount"))).
	OnConflict(query.OnConflict("day").DoUpdate("total")).
	Exec(ctx) // rows inserted or updated
```

- `Exec` counts each row that was inserted or updated once, also one that already held the values.
- With `Filter`, an existing row that doesn't meet the conditions is left as it is and not counted. Unlike in an `Upsert` that is no error, since the statement is about many rows. MySQL and MariaDB have no such condition, and return an error that matches `liteorm.ErrUnsupported`.
- No two rows of the source may have the same conflict columns. Postgres and SQL Server return an error and write nothing, while SQLite, MySQL and MariaDB apply them in turn. Group the source by those columns, as above.
- No `autoupdatetime` column is stamped: `Set(updatedAt.To(time.Now()))` on the insert and `DoUpdate("updated_at")` on the conflict do it.

`Returning(ctx)` in the place of `Exec` gives the rows it would count as `[]T`, with their keys and defaults, on every backend but MySQL and MariaDB.

## Writing another table

`Table(name)` runs an update or a delete on another table with the columns of `T`: a table for each month or tenant, or an archive, whose name is only known at run time. `SelectBuilder.From` does it for reads:

```go
table := fmt.Sprintf("events_%d", year)
old, err := query.Select[Event](db).From(table).Filter(query.Col[bool]("sent").Eq(false)).All(ctx)
// ...
n, err := query.Update[Event](db).Table(table).
	Set(query.Col[bool]("sent").To(true)).
	Filter(query.Col[int64]("id").In(ids...)).
	Exec(ctx)
```

Everything else is as for the table of `T`: the checks against the model, the codecs, what `Returning` reads back, and the refusal of a write without conditions. The builders have no soft delete, so `Delete` removes the rows of either table for good. The name is one identifier, [as in `TableName()`](declaring-models.md): it takes no schema.

A typed column that is qualified with `T`'s own table, such as a generated `EventColumns.ID.Of("events")` that code shares between the tables, follows to the other one, in `Set`, in conditions and in their subqueries. A subquery reads the table of its own model all the same, so give it a `From` when it should read the other table. Where the own table is read as well, by the `From` of the update or by a subquery, the column is that table's, as [for reads](query-advanced.md#reading-another-table). SQL text, such as a `Where` fragment or the source of `UPDATE … FROM`, is sent as you write it.

## UPDATE … FROM

`From(source)` adds a correlated `UPDATE … FROM` — set columns from another table (or a `VALUES` list), which is also how you set many rows to *different* values in one statement. `ToRaw` assigns a raw expression rather than a bound value. Gated by `FeatUpdateFrom` (Postgres / SQLite / SQL Server; MySQL, which uses `UPDATE … JOIN`, raises a clear build error):

```go
// age += adjustments.delta, joined per row
_, err := query.Update[Person](db).
	Set(query.Col[int]("age").ToRaw("age + adj.delta")).
	From("adjustments AS adj").
	Where("people.id = adj.person_id").
	Exec(ctx)
```

The source may have columns of the same names. `Inc` and `Dec`, a column that you pass to `ToRaw` or `Where` as an argument, and what `Returning` reads are those of the table that is written; in `Filter` say so with `.Of("people")`, and in SQL text write the table's name. To read other rows of the table that is written, put it in a subquery, `From("(SELECT * FROM people) AS other")`: SQL Server takes the table itself under an alias, `From("people AS other")`, for the rows to write, where the other databases join them, so that is a build error there.

## RETURNING

`Returning(ctx)` runs the write and scans the changed rows back as `[]T` — via `RETURNING` (Postgres/SQLite) or `OUTPUT` (SQL Server); it errors on MySQL, which has neither:

```go
restocked, err := query.Update[Product](db).
	Set(query.Col[int64]("stock").ToRaw("stock + ?", 100)). // a raw expression, not just a value
	Filter(query.Col[string]("category").Eq("electronics")).
	Returning(ctx) // []Product, the updated rows
```

`Delete[T].Returning(ctx)` returns the deleted rows the same way.

On SQL Server, `Returning` routes the `OUTPUT` rows `INTO` a table variable and selects them back in the same batch, so it works on a table with triggers (SQL Server rejects a bare `OUTPUT` there). Each column of the table variable takes the type a field's `type:` tag declares, when it declares one, so a column such as `UNIQUEIDENTIFIER` comes back exactly as a `Select` returns it; a declared `VARCHAR`, `CHAR` or `TEXT` takes `NVARCHAR(MAX)`, which holds the characters of any collation, and a declared `ROWVERSION` takes `BINARY(8)`. Otherwise the type follows the Go type of the stored value — for a field with a [codec](field-codecs.md), the codec's storage type (text, bytes or an integer), not the field's: integers, floats, booleans, `[]byte` and `time.Time` take their usual column types, and text and every other Go type take `NVARCHAR(MAX)`, so a returned value is never cut short whatever the column's declared size. A `time.Time` comes back through `DATETIME2`, so a `DATETIMEOFFSET` column loses its offset on this path; read such rows back with a `Select` instead.

### Old and new values

For an audit log you need the row as it was, too. `ReturningChanges(ctx)` runs an update and returns a `[]query.Change[T]`, each changed row `Before` and `After`, from the one statement, so no other transaction's write can fall between the two:

```go
changes, err := query.Update[Product](db).
	Set(query.Col[int64]("price").Inc(100)).
	Filter(query.Col[string]("category").Eq("electronics")).
	ReturningChanges(ctx)
for _, c := range changes {
	log.Printf("product %d: price %d -> %d", c.After.ID, c.Before.Price, c.After.Price)
}
```

Both halves read the columns `Returning` reads, through the same codecs. It needs `dialect.FeatReturningOld`: SQL Server (`OUTPUT DELETED, INSERTED`, through a table variable as above) and Postgres 18 or later (`RETURNING OLD, NEW`), which `postgres.Open` detects. On any other backend it returns an error matching `liteorm.ErrUnsupported` and writes nothing; there, read the rows in a transaction, with [`ForUpdate`](concurrency.md#pessimistic-locking) where the backend has it, and then update them.

## See also

- [Reading data](query-reading.md) — the predicates that scope these writes.
- [Joins & subqueries](query-joins.md) — correlated `UPDATE`/`DELETE` via subquery predicates.
- [Transactions](transactions.md) — grouping writes atomically.
- [Errors](errors.md) — the normalized constraint/conflict errors these writes return.
- [The orm front-end](orm.md) — the declarative repository with hooks and associations.
