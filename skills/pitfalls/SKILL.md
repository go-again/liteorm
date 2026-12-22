---
name: pitfalls
description: Use when liteorm code behaves unexpectedly, or proactively before writing it, to avoid the common gotchas around loading, soft delete, types, and dialect-gated operators.
---

# liteorm pitfalls

The gotchas that trip people up, with the fix.

## Associations

- **No lazy loading.** Accessing `post.Comments` without first calling `orm.Load` gives a zero/empty value, not the rows. Load explicitly: `orm.Load[Post, Comment](ctx, sess, posts, "Comments")`. It is N+1-safe — exactly one query per call regardless of parent count.
- **Nested eager load uses a dotted path.** `orm.LoadPath[Post](ctx, sess, posts, "Author.Company")` (or `Preloader.With("A.B")`) walks it in one call — one batched query per segment, still N+1-safe. A single `orm.Load` loads just one relation level.
- **`orm.Attach` for m2m links** — inserting into a join table is a separate call; `Load` reads, `Attach` writes.

## Soft delete

- **Default reads exclude deleted rows.** Use `repo.IncludeDeleted()` or `repo.OnlyDeleted()` when you need them, and `ForceDelete` for a hard delete.
- **The column must be a nullable time with the `soft_delete` tag** — `DeletedAt sql.NullTime \`orm:"deleted_at,soft_delete"\`` (`*time.Time` and `sql.Null[time.Time]` work too). A plain `time.Time` doesn't: Create writes its zero value instead of NULL, so every new row reads as deleted. Without the tag the field is an ordinary column.
- **Unique indexes on soft-delete models are partial** (`WHERE deleted_at IS NULL`), so a soft-deleted row frees its unique key for reuse. That's intended. Exception: MariaDB and MySQL before 8.0.13 have no partial or functional indexes, so there the unique index covers all rows and a soft-deleted row's value can't be reused.

## Types on SQLite

- **A `time.Time` column needs TIMESTAMP affinity** in hand-written DDL: `added_at TIMESTAMP NOT NULL`. SQLite has no native date type, so the column type must carry the affinity for round-trips to work. AutoMigrate handles this; raw `CREATE TABLE` is on you.
- **Bools round-trip as 0/1** on SQLite (stored as `INTEGER`). A `bool` Go field maps to an `INTEGER NOT NULL` column; `Col[bool]("active").Eq(true)` works as expected — just don't expect a literal `TRUE`/`FALSE` type in the DDL.

## query.Raw and scalars

- **`query.Raw[T]` needs T to be a struct.** It maps rows into struct fields (use `db:"col"` tags for aliases); a scalar `T` such as `int64` or `string` is an error.
- **For a scalar result**, use `query.Pluck` (a typed column, `[]V`) or `query.PluckExpr` / `PluckExprFirst` (a raw expression with `?` args, `[]V` / `V`), scan one row by hand (`db.QueryRowContext(ctx, sql, args...).Scan(&n)`, on a `*DB` or `*BoundTx`; `sess.QueryContext` + `rows.Scan(&n)` on any `Session`), or use the codegen scalar path (a `:one`/`:many` query whose result type is `int64`/`string`/etc. emits a direct `rows.Scan`).

## Dialect-gated operators

- **JSONB `Contains` (`@>`) and all array operators are Postgres-only.** The query builder rejects them at BUILD time on other dialects (a clear error, not opaque SQL at the DB). Plain JSON path extraction (`JSON("c").Key("k").Eq(...)`, `FeatJSONPath`) also works on SQLite, but MySQL and SQL Server reject it at build time.
- **Raw `Where("...")` fragments are not column-validated** — only typed `Filter` predicates are, so typos in a raw fragment fail at the database, not at build. Reach for a typed predicate first: `Eq`/`Like`/`HasPrefix`/`HasSuffix`/`Contains`/`In`/`EqCol`, `query.Match` (SQLite), `UpdateBuilder.Inc`/`Dec`, `OnConflict(...).DoNothing()`, and `ExistsSubquery` cover most former raw fragments.

## Sessions & transactions

- **Pick one front-end's Session and pass a transaction to both.** Both `query` and `orm` take a `liteorm.Session`; `*liteorm.DB` and a `*BoundTx` both satisfy it. Write via `orm.NewRepo[T](tx)` and read via `query.Select[T](tx)` on the same tx freely.
- **Don't end a transaction you didn't begin.** `Commit`/`Rollback` on the `tx` passed to a `liteorm.Transaction` function return `liteorm.ErrManagedTransaction` and the work is rolled back; return an error to roll back.
- **Nested `tx.Begin(ctx)` is a savepoint** — its `Rollback` undoes only that savepoint, not the outer tx. Two open at once are a stack: ending the older ends the newer, whose handle then returns `sql.ErrTxDone`.
- **Finish what a `db.RunPinned` callback begins.** A transaction it leaves open is rolled back and reported as an error; the pinned handle returns `sql.ErrConnDone` once the callback has returned.
- **`uint64` above `math.MaxInt64`, NaN and ±Inf are refused** as arguments on every backend (`liteorm.ErrInvalidArgument`). Use a nullable field for "no value".

## Migrations

- **AutoMigrate is additive only** — it never drops columns or alters types. Destructive changes go through `orm.GenerateMigration` + the migrate runner.
- **A dirty migration ledger blocks `Up`/`Rollback`** — fix the DB by hand, then `Force` to the correct version.
- **Named indexes must be unique per schema on SQLite and Postgres.** Index names there are schema-wide, so `index:idx_x` reused on two tables makes `AutoMigrate` fail with "already exists" on every start (as under gorm). Include the table in explicit index names; generated `ux_`/`ix_<table>_<column>` names already do.

## Hooks

- **A mis-signed hook is silently never called.** Hooks are found by a runtime type assertion on `*T`, so a method whose signature is off (a missing `ctx`, `*orm.Event[Other]`) is just a method. Pin every hook so the mistake fails the build: `var _ orm.BeforeCreateHook[Post] = (*Post)(nil)` (one per hook: `AfterCreateHook`, `BeforeUpdateHook`, `AfterUpdateHook`, `BeforeDeleteHook`, `AfterDeleteHook`, `BeforeSaveHook`, `AfterSaveHook`, `AfterFindHook`). The signature is `func (t *T) BeforeCreate(ctx context.Context, ev *orm.Event[T]) error`. Returning an error aborts the operation.
- **A value-receiver hook fires, but its changes are lost.** `func (p Post) BeforeCreate(...)` is in `*Post`'s method set, so it runs and passes the pin, but on a copy: assigning `p.Slug` changes nothing that is written. Use a pointer receiver (or mutate `ev.Model`).

## Deeper

- Guide: [../../docs/guides/query.md](../../docs/guides/query.md)
- API: https://pkg.go.dev/liteorm.org
