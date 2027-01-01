---
name: pitfalls
description: Use when liteorm code behaves unexpectedly, or proactively before writing it, to avoid the common gotchas around loading, soft delete, types, transactions, SQLite's single writer, NULL ordering, changed indexes, and dialect-gated operators.
---

# liteorm pitfalls

The gotchas that trip people up, with the fix.

## Associations

- **No lazy loading.** Accessing `post.Comments` without first calling `orm.Load` gives a zero/empty value, not the rows. Load explicitly: `orm.Load[Post, Comment](ctx, sess, posts, "Comments")`. It is N+1-safe — exactly one query per call regardless of parent count.
- **Nested eager load uses a dotted path.** `repo.Preload("Author.Company")` with the read, or `orm.LoadPath[Post](ctx, sess, posts, "Author.Company")` (or `Preloader.With("A.B")`) on rows you have, walks it in one call — one batched query per segment, still N+1-safe. A single `orm.Load` loads just one relation level.
- **Inserts don't cascade, and say so.** `Create` with a filled `post.Comments` (or `post.Author` with `AuthorID` zero) is an error naming the field: use `repo.CreateWithRelations(ctx, &post)`, or create those rows yourself and use `repo.Omit("Comments").Create(ctx, &post)`. A belongs-to is never created for you.
- **Don't retry with structs from a rolled-back transaction.** They keep the keys they were given, so in `CreateWithRelations` a many-to-many target that was new now stands for an existing row and fails with `ErrNoRows`. Build the values inside the `TransactionRetry` callback.
- **`orm.Attach` for m2m links** — inserting into a join table is a separate call; `Load` reads, `Attach` writes.

## Keys

- **A value in an auto-increment key is ignored by an insert.** `Create(ctx, &User{ID: 5})`, or `Insert` of `query.Repo`, stores the next generated key and puts it in the struct. Tag the key `orm:"id,pk,omitzero"` to have set keys written, for seeds, imports and fixtures; a gorm-tagged model has that already, so there an insert of a copied struct needs `ID = 0` first. On Postgres, move the sequence past them afterward; see the orm-models skill.

## Soft delete

- **Default reads exclude deleted rows.** Use `repo.IncludeDeleted()` or `repo.OnlyDeleted()` when you need them, and `ForceDelete` for a hard delete.
- **`Upsert` through a filtered view is an error, `Create` ignores the view.** `repo.Where("tenant = ?", t)` confines reads and writes by key (`Update`, `Save`, `Delete`, … → `ErrNoRows` outside). An `Upsert` could update another tenant's row, so it is refused there unless it is `DoNothing`: use `Save`, or `Create` and `Update`. Inserts store the row as given.
- **`query.Delete` ignores soft delete**: its rows are gone for good. `repo.Where(...).DeleteMatching(ctx)` marks them deleted instead.
- **The column must be a nullable time with the `softdelete` tag** — `DeletedAt sql.NullTime \`orm:"deleted_at,softdelete"\`` (`*time.Time` and `sql.Null[time.Time]` work too; in JSON only the pointer is `null` or the time, the others are objects). Any other type, a plain `time.Time` included, is a schema error. Without the tag the field is an ordinary column, except a `gorm.DeletedAt` (also in `gorm.Model`), which soft-deletes by its type; `softdelete:false` turns that off.
- **`FirstOrCreate` races.** It looks, then inserts: two callers may both find nothing, and one then gets `ErrUnique`. When exactly one of them must know that it was first, use `CreateIfAbsent(ctx, &v, "col")`, one statement, and read the row afterward.
- **Unique indexes on soft-delete models are partial** (`WHERE deleted_at IS NULL`), so a soft-deleted row frees its unique key for reuse. That's intended; `uniqueindex:name:includedeleted` (`uniqueindex::includedeleted` unnamed) keeps the key taken. Exception: MariaDB and MySQL before 8.0.13 have no partial or functional indexes, so there the unique index covers all rows, a soft-deleted row's value can't be reused, and an `Upsert` that conflicts with one updates it in place, still deleted unless the update list has `deleted_at` (the default one does), as with `includedeleted` everywhere.

## Types on SQLite

- **A `time.Time` column needs TIMESTAMP affinity** in hand-written DDL: `added_at TIMESTAMP NOT NULL`. SQLite has no native date type, so the column type must carry the affinity for round-trips to work. AutoMigrate handles this; raw `CREATE TABLE` is on you.
- **Bools round-trip as 0/1** on SQLite (stored as `INTEGER`). A `bool` Go field maps to an `INTEGER NOT NULL` column; `Col[bool]("active").Eq(true)` works as expected — just don't expect a literal `TRUE`/`FALSE` type in the DDL.

## query.Raw and scalars

- **`query.Raw[T]` fills a struct by column name, or reads one column.** Use `db:"col"` tags for aliases. A `T` such as `int64`, `string`, `time.Time` or `sql.NullString` takes a one-column result; several columns are an error. Its SQL takes the backend's own placeholders; `query.RawWithMarkers[T]` takes `?` markers on every backend.
- **A mismatched alias is silent by default**: the column is discarded and the field stays zero. Open the DB with `liteorm.WithStrictScan(true)` to make either an error.
- **NULL into a plain `bool` is an error**, as into a `string`, `int64` or `time.Time`. Use `*bool` or `sql.NullBool` for a nullable column, a column added to a table with rows included, or open the DB with `liteorm.WithNullAsZero(true)` to read such a NULL into any struct field as its zero value (a full `Update` then writes the zero back, which breaks a unique index at the second `""`: use `UpdateOnly` with column names, and `ToNull()` to write NULL; `Pluck` and scalar `Raw` still fail).
- **For a scalar of a typed query**, use `query.Pluck` (a typed column, `[]V`) or `query.PluckRaw` / `PluckRawFirst` (a raw expression with `?` args, `[]V` / `V`), scan one row by hand (`db.QueryRow(ctx, sql, args...).Scan(&n)`, on a `*DB`, `*Tx` or `Transactor`; `sess.Query` + `rows.Scan(&n)` on any `Session`), or use the codegen scalar path (a `:one`/`:many` query whose result type is `int64`/`string`/etc. emits a direct `rows.Scan`).

## Dialect-gated operators

- **JSONB `Contains` (`@>`) and all array operators are Postgres-only.** The query builder rejects them at BUILD time on other dialects (a clear error, not opaque SQL at the DB). Plain JSON path extraction (`JSON("c").Key("k").Eq(...)`, `FeatJSONPath`) also works on SQLite, but MySQL and SQL Server reject it at build time.
- **A claim with `OnConflict(...).DoUpdate(...).Filter(cond)` must update what `cond` tests.** `Filter(createdAt.Lt(cutoff))` without `created_at` in `DoUpdate` leaves the row old, so every caller gets it. The same when an insert stores a zero `CreatedAt`, year 1: tag it `omitzero,default:now()`, or set the time. And `InsertIfAbsent` + filtered `query.Update` needs a loop: 0 updated rows can also mean that a cleanup deleted the row in between.
- **Raw `Where("...")` and `query.RawPredicate("...")` fragments are not column-validated** — only typed `Filter` predicates are, so typos in a raw fragment fail at the database, not at build. (Pass the column as an argument, `Where("? > now()", expiresAt)`, to have it checked and quoted.) Reach for a typed predicate first: `Eq`/`Like`/`HasPrefix`/`HasSuffix`/`Contains`/`In`/`EqCol`, `query.Match` (SQLite), `Col[V].Inc`/`Dec` assignments in `Set`, `OnConflict(...).DoNothing()`, column tokens as `ToRaw` arguments (`n.ToRaw("? + ?", n, n.Proposed())` in an upsert), and `ExistsAs` cover most former raw fragments.

## Sessions & transactions

- **Pick one front-end's Session and pass a transaction to both.** Both `query` and `orm` take a `liteorm.Session`; `*liteorm.DB` and a `*Tx` both satisfy it. Write via `orm.NewRepo[T](tx)` and read via `query.Select[T](tx)` on the same tx freely.
- **Don't end a transaction you didn't begin.** `Commit`/`Rollback` on the `tx` passed to a `liteorm.Transaction` function return `liteorm.ErrManagedTransaction` and the work is rolled back; return an error to roll back. The same goes for one made by `WrapTx`, which the code that began it ends, and for one you lend with `postgres.Tx`/`SQLTx`: the borrower must leave it open.
- **`liteorm.TransactionRetry(ctx, tx, …)` on a transaction doesn't retry.** A deadlock or a serialization failure ends or dooms the whole transaction, so return the error and let the outermost `TransactionRetry` run it all again.
- **A transaction ends with the context of its `Begin`.** When that is done, LiteORM rolls back by itself, and `Commit(otherCtx)` returns `context.Canceled` or `context.DeadlineExceeded`. Don't begin with a short timeout meant for the `BEGIN` alone; begin with the context the whole transaction may take.
- **Nested `tx.Begin(ctx)` is a savepoint** — its `Rollback` undoes only that savepoint, not the outer tx. Two open at once are a stack: ending the older ends the newer, whose handle then returns `sql.ErrTxDone`.
- **Don't go on in a transaction after a canceled write (SQLite) or a deadlock (MySQL).** The database has ended it, and a later statement on the `tx` is stored on its own. Return the error. Only a nested transaction notices: from then on the outer `tx` returns `liteorm.ErrTransactionLost`. (On a remote quicSQL session the next use of the `tx` notices, nested or not, also after a canceled read.) A statement canceled while it runs also ends the transaction on Postgres, MySQL and MariaDB, even in a nested one: the driver closes the connection.
- **Don't change the schema inside a transaction on MySQL/MariaDB.** `CREATE`/`ALTER`/`DROP` (so `AutoMigrate` too) commit what came before without an error, the rest is stored statement by statement, and a transaction nested after it returns `liteorm.ErrTransactionLost`.
- **Finish what a pinned connection begins.** `db.RunPinned(ctx, func(pinned *liteorm.DB) error { … })` closes the rows and rolls back the transaction its callback leaves open, and reports the transaction as an error; the pinned handle returns `sql.ErrConnDone` once the callback has returned. The `release` func of `sqlite.PinNative` / `sqlite.PinConn` does the same, so check its error.
- **Server bug of MySQL 9 and later (seen in 9.7 and 26.10):** a row found by its key, a left join, and an `OR` that compares a selected integer column of the joined table with an argument (`o.score = ? OR o.score IS NULL`) reads the argument where the column is NULL. Compare with `RawPredicate("o.score <=> ?", v)` there.
- **Don't use `interpolateParams=true` with `FLOAT` columns on MySQL/MariaDB.** The server then sends each number with six digits (16777216 reads as 16777200), and a later save stores that. Without the option LiteORM prepares such queries. `DOUBLE`, the default for float fields, is exact either way.
- **`uint64` above `math.MaxInt64`, NaN and ±Inf are refused** as arguments on every backend (`liteorm.ErrInvalidArgument`). Exception: a MySQL/MariaDB field tagged `type:bigint unsigned` takes every `uint64`, as do typed predicates, keys and relations on it; tag the foreign keys too, and only columns that really are unsigned. Raw SQL arguments stay refused. Use a nullable field for "no value". So is a written time outside the years 1 to 9999 on SQL Server, and any time outside 0 to 9999 on SQLite, and a string that isn't valid UTF-8 on a remote quicSQL session (use `[]byte`).

## Row locks on SQL Server

- **A lock covers one table.** `ForUpdate`/`ForNoKeyUpdate`/`ForShare`/`ForKeyShare` on a select with a join or from a `FromSubquery` is a build error; lock each table's rows in its own select, on the same `tx`.
- **`ForShare` and `ForUpdate` don't exclude each other there.** Transactions that must take turns all use `ForUpdate`.
- **`SkipLocked` in a serializable or snapshot transaction fails and ends the transaction.** Use the default level.
- **A queue's `Limit` needs an indexed `OrderBy`,** such as the primary key. Otherwise the server locks every row it sorts, and the other workers find none.

## SQLite has one writer

- **A write through `db` inside an open transaction waits for itself.** The transaction holds the write lock, so the other connection gives up after the busy timeout with `liteorm.ErrLockTimeout`. Pass the `tx` to everything the transaction does.
- **Keep write transactions short.** `sqlite.Open` begins them with `BEGIN IMMEDIATE`, so the lock is held from `Begin` to `Commit`. Do slow work before, use `liteorm.TxOptions{ReadOnly: true}` for long reads (it never waits for the writer), and `liteorm.TransactionRetry` where writers collide.
- **`sqlite.OpenConfig` applies only the pragmas you give it.** Pass `Pragmas: gosqlite.RecommendedPragmas()` (WAL, busy timeout, foreign keys), or start from it. `TxLock: "deferred"` brings back the read-then-write failure `liteorm.ErrSerialization`, which only re-running the transaction resolves.

## Ordering

- **NULL sorts as the smallest value on every backend** for `query.Asc` / `query.Desc`, in `query.Select` and in `orm`'s `Repo.OrderBy` alike; use `.NullsFirst()` / `.NullsLast()` to choose. `query.RawOrderTerm("...")` is sent as written, so there Postgres puts NULLs last under `ASC` and the others first. A `notnull` field is taken at its word: on Postgres its term names no NULL order, so where the live column has NULLs all the same (`AutoMigrate` adds a column without a default to an existing table as nullable), place them yourself.
- **`LIMIT` without a total order is not stable paging.** End the `OrderBy` with the primary key.
- **SQL Server ids in a `[]byte` or an `any` are the server's bytes**, with the first three groups reversed: never make a `uuid.UUID` of them. Read a `UNIQUEIDENTIFIER` into a `string`, `uuid.UUID` or the driver's `UniqueIdentifier`, which get the id itself (text in lower case). A relation between a `[]byte` key and a `uuid.UUID` or string key is an error, on Postgres too: give both fields one type.

## Performance

- **A slow query:** print `query.Select[T](db)….ExplainPlan(ctx)` (SQLite; `liteorm.ErrUnsupported` elsewhere) and look for a `SCAN` of a large table.
- **Requests that hang under load:** check `stats, ok := db.Stats()`. A growing `WaitCount` means every connection is taken, often by rows never closed or a transaction never ended.

## Migrations

- **AutoMigrate is additive only** — it never drops columns or alters types. Destructive changes go through `orm.GenerateMigration` + the migrate runner.
- **A changed index is not replaced by default.** When a live index differs from the model's (other columns, order, uniqueness or predicate), `AutoMigrate` keeps it and logs a warning. Pass `orm.WithReplaceChangedIndexes()` to replace it, or `orm.WithChangedIndexReport(func(c orm.IndexChange) { … })` to be told of each one, for example to fail a deploy check.
- **A dirty migration ledger blocks `Up`/`Rollback`** — fix the DB by hand, then `Force` to the correct version.
- **Named indexes must be unique per schema on SQLite and Postgres.** Index names there are schema-wide, so `index:idx_x` reused on two tables makes `AutoMigrate` fail with "already exists" on every start. Include the table in explicit index names; generated `ux_`/`ix_<table>_<column>` names already do.

## Hooks

- **A mis-signed hook is never called.** Hooks are looked up at run time, so a method whose signature is off (a missing `ctx`, `*orm.Event[Other]`) is just a method; the only sign is one `Warn` log line per model ("a method named like a hook never runs"), and none for a typo in the name. Pin every hook so the mistake fails the build: `var _ orm.BeforeCreateHook[Post] = (*Post)(nil)` (one per hook: `AfterCreateHook`, `BeforeUpdateHook`, `AfterUpdateHook`, `BeforeDeleteHook`, `AfterDeleteHook`, `BeforeSaveHook`, `AfterSaveHook`, `AfterFindHook`). The signature is `func (t *T) BeforeCreate(ctx context.Context, ev *orm.Event[T]) error`. Returning an error aborts the operation.
- **Two embedded structs with the same hook cancel out.** A hook on an embedded struct (`func (b *Base) BeforeCreate(ctx, ev *orm.Event[Base]) error`) runs for the model, by Go's promotion rules: the model's own method hides it, and two bases side by side that both have it promote neither (logged at `Warn`). Declare the hook on the model and call `m.Base.BeforeCreate` from it. A named `embedded` field promotes nothing.
- **Don't load relations in `AfterFind`.** The hook runs for every row read, related rows of `Load`/`LoadPath`/`Preloader` included, so a load in it is a query per row, and two models whose hooks load each other never end. Load relations where the rows are read, or use `query.Select` in the hook, which fires none.
- **A value-receiver hook fires, but its changes are lost.** `func (p Post) BeforeCreate(...)` is in `*Post`'s method set, so it runs and passes the pin, but on a copy: assigning `p.Slug` changes nothing that is written. Use a pointer receiver (or mutate `ev.Model`).

## Deeper

- Guides: [query](../../docs/guides/query.md) · [concurrency](../../docs/guides/concurrency.md) · [migrations](../../docs/guides/migrations.md) · [performance](../../docs/guides/performance.md)
- API: https://pkg.go.dev/liteorm.org
