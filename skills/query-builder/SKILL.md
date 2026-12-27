---
name: query-builder
description: Use when writing explicit typed queries with liteorm's query front-end — Select[T] and typed Col predicates, joins, GROUP BY/HAVING, unions and set ops, subqueries/EXISTS, CTEs, window functions, Pluck/aggregates, row locking, JSON/array operators, multi-row Update/Delete builders, INSERT … SELECT (InsertFrom), Iter streaming, Raw, or the query.Repo CRUD (Insert/InsertMany/Upsert/UpsertMany).
---

# query builder

Import `liteorm.org/query`. Build a typed `SelectBuilder[T]` with `query.Select[T](sess)`, chain clauses, then call a terminal. Predicates are typed by value and validated against the model's columns at build time (an unknown column is an error, not silent SQL).

The tables must exist first. `orm.AutoMigrate[User](ctx, db)` (or `orm.AutoMigrateAll(ctx, db, []any{User{}, Order{}})`) from `liteorm.org/orm` creates them from the same structs, in a program that otherwise uses only `query`.

## Build a SELECT

```go
users, err := query.Select[User](sess).
    Filter(query.Col[string]("status").Eq("active")).
    OrderBy(query.Desc(query.Col[time.Time]("created_at"))).
    Limit(20).Offset(40).
    All(ctx)
```

| Clause | Method |
| --- | --- |
| Typed predicates (AND-joined) | `.Filter(preds...)` |
| Raw predicate (escape hatch) | `.Where("col > ?", v)`; one with an `OR` stays one condition next to others |
| Raw condition as a value | `query.RawPredicate("data ->> 'sub' = ?", id)` is a `query.Predicate`: use it in `Filter`, `query.Or/And/Not`, and share it between a select, an update and a delete; the number of `?` is checked. A column token among the args, here and in `Where`, `Having` and the joins, is written as its quoted, checked name: `RawPredicate("? < now() - ?::interval", createdAt, 24*time.Hour)`; `.Of("t")` for another table |
| Distinct | `.Distinct()` |
| Join (raw / typed) | `.Join(clause, args...)`, `.InnerJoin(table, on, args...)`, `.LeftJoin`, `.RightJoin`, `.FullJoin` (not MySQL), `.CrossJoin(table)`; under an alias, also for a self-join: `.JoinAs(query.LeftJoin, "m", "employees", "m.id = employees.manager_id")`, columns with `.Of("m")` (`LeftJoin("employees m", …)` is an error) |
| Group / having | `.GroupBy(exprs...)`, `.Having("frag", args...)` |
| Override SELECT list | `.Project(cols...)` (raw), or `.ProjectExprs(exprs...)` with the typed items of `Into`, for a subquery, CTE, derived table or union arm |
| Order / paginate | `.OrderBy(query.Asc(col), query.Desc(col))`, `.Limit(n)`, `.Offset(n)` (each works alone; `Limit(0)` = no rows; negative = build error) |
| Compound | `.Union(other)`, `.UnionAll(other)` |

`OrderBy` takes `query.Asc/Desc(col)` terms and `GroupBy` takes `query.Col[V]("x").Expr()` items, validated against the model and dialect-quoted; for a raw term (a collation, a function) wrap it in `query.RawOrderTerm("...")` or `query.RawExpr("...")`. Terms compose in call order. NULL sorts as the smallest value on every backend (first under `Asc`, last under `Desc`); chain `.NullsFirst()` / `.NullsLast()` on an `Asc`/`Desc` term to choose.

Terminals: `.All(ctx) ([]T, error)`, `.First(ctx) (T, error)` (`ErrNoRows` if empty), `.Count(ctx) (int64, error)` (row count), `.Exists(ctx) (bool, error)`, `.Iter(ctx) iter.Seq2[T, error]`.

Typed aggregates (free functions over a builder): `query.Sum/Min/Max(ctx, b, col)` return the column's type, `query.Avg(ctx, b, col)` returns `float64`, `query.CountCol(ctx, b, col)` returns `int64` — whole-set, NULL → zero. An integer average keeps its fraction and an integer sum is computed in 64 bits on every backend; use `query.Col[int64]` when the sum may exceed the column's type. Pluck one column to a slice: `query.Pluck(ctx, b, col)` → `[]V`. On a field with a codec `Pluck`/`Min`/`Max` decode when `V` can hold the field's value (its type, a pointer, a `sql.Null`) and read the stored form into any other `V` or with `.Unvalidated()`; `Min`/`Max` go by the order of the stored form. For a **grouped** aggregate, project into a result struct with `query.Into[T, R](ctx, b, fields...)` using `col.Expr()` and `query.SumAs/AvgAs/MinAs/MaxAs/CountAs/CountDistinctAs(col, alias)` (plus `query.Name` for a plain item and `query.RawExpr("lower(?)", col).As("name")` for a raw one, whose `?` take columns and values).

```go
total, _ := query.Sum(ctx, query.Select[Order](sess).Filter(paid), query.Col[int64]("total"))
rows, _ := query.Into[Order, Stat](ctx,
    query.Select[Order](sess).GroupBy(query.Col[int64]("customer_id").Expr()),
    query.Col[int64]("customer_id").Expr(), query.SumAs(query.Col[int64]("total"), "revenue"))
```

## Typed predicates

`query.Col[V]("name")` gives a `Column[V]`; its operators take values of type `V`. `V` must fit the field's type, or the query fails before any SQL runs: `Col[string]` on a bool or integer field is an error. Any integer type fits an integer or float field, a pointer or `sql.Null*` counts as its base type, `Col[any]` and `driver.Valuer`/`sql.Scanner` types are not checked. On a field with a codec, `Eq`/`Ne`/`In`/`NotIn` compare with the encoded value, `Gt`/`Ge`/`Lt`/`Le` work only when the codec stores integers (`unixtime`) and are an error otherwise, and `Like` and its relatives match the stored text.

```go
query.Col[string]("category").Eq("books")
query.Col[float64]("price").Gt(50)            // Eq Ne Gt Ge Lt Le
query.Col[string]("name").Like("%Pro%")             // raw pattern
query.Col[string]("name").HasPrefix("Pro")          // HasSuffix / Contains — % and _ escaped literally
query.Col[string]("category").In("books", "home")   // NotIn too
query.Col[int64]("deleted_at").IsNull()             // IsNotNull too
query.Col[int64]("post_id").EqCol(query.Col[int64]("id").Of("posts")) // column = column (correlation)
query.Match(query.Col[string]("body"), "rocket")                       // SQLite MATCH (FTS5/spellfix/vec); rejected off SQLite
```

`HasPrefix`/`HasSuffix`/`Contains` escape `%`/`_` so user input matches literally (the safe substring search). `query.Match` is SQLite-only and feature-gated.

A predicate's column is validated against the model's schema — an undeclared name is a build-time error (catches typos). For a column that exists on the underlying table but isn't a model field — a virtual table's HIDDEN constraint columns (spellfix1's `scope`, FTS5/vec hidden cols) or the implicit `rowid`/`oid` — chain `.Unvalidated()` to waive that check; the column stays typed and dialect-quoted, only the "is it declared?" guard is skipped. It composes everywhere a `Column[V]` is accepted (`Filter`, `Asc`/`Desc`, `Pluck`, `Expr`, the aggregates, window functions and window ordering, `InSubquery`). `.Of("t")` composes the same way, rendering `"t"."col"` in every one of those positions; validation still checks the bare name against the model, so a joined table's column that isn't on the model needs `.Of("t").Unvalidated()`:

```go
query.Col[int]("scope").Unvalidated().Le(2)   // vtab HIDDEN column — renders "scope" <= ?
```

Combine with `query.And(...)`, `query.Or(...)`, `query.Not(p)`:

```go
query.And(
    query.Col[string]("category").Eq("electronics"),
    query.Or(query.Col[int64]("stock").Gt(0), query.Col[bool]("featured").Eq(true)),
)
```

A raw fragment takes a slice after `IN`: `Where("id IN ?", ids)`, `IN (?)` and the `NOT IN` forms render one parameter per element, in every fragment with arguments and in `RawWithMarkers`/`ExecWithMarkers` (not `query.Raw`). Empty: `IN` matches nothing, `NOT IN` everything. Elsewhere a slice is one value (`= ANY(?)` on Postgres); `[]byte` and a `driver.Valuer` always are.

An empty `query.Or()` matches no row (`1=0`); an empty `query.And()` matches every row (`1=1`). An Update/Delete whose filters all match every row (empty `And()`, `NotIn()` of nothing, `Where("id NOT IN ?", empty)` alone, or a text that joins only such tests) is refused like a WHERE-less write; a text with another condition isn't judged (`a NOT IN ? OR b = 1` with an empty list writes every row; use `query.Or`). A zero `query.Predicate{}` is an error.

## Joins

```go
query.Select[Product](sess).
    Distinct().
    InnerJoin("reviews", "reviews.product_id = products.id").
    Where("reviews.rating >= ?", 5).
    All(ctx)
```

The table identifier is dialect-quoted; the ON condition is raw SQL (it spans tables) and may carry `?` markers.

## Subqueries: IN and EXISTS

`InSubquery` takes a subquery that must `Project` (or `ProjectExprs`) exactly one column:

```go
fiveStar := query.Select[Review](sess).Project("product_id").
    Filter(query.Col[int64]("rating").Ge(5))

query.Select[Product](sess).
    Filter(query.Col[int64]("id").InSubquery(fiveStar)).   // NotInSubquery too
    All(ctx)
```

`Exists` / `NotExists` wrap a (usually correlated) subquery — `Project("1")` and correlate via a raw `Where`:

```go
anyReview := query.Select[Review](sess).Project("1").
    Where("reviews.product_id = products.id")

query.Select[Product](sess).Filter(query.Exists(anyReview)).All(ctx)
```

Subquery columns are validated when placed in the predicate, so the error surfaces from the outer terminal before any SQL runs. Placeholders are renumbered correctly per dialect.

To *project* a correlated EXISTS as a boolean column (not filter on it), use `query.ExistsAs(sub, alias)` in `Into`, correlating with `EqCol`. It renders a portable `CASE WHEN EXISTS (...) THEN 1 ELSE 0 END`, scanning into a `bool` on every backend:

```go
hasReview := query.ExistsAs(
    query.Select[Review](sess).Filter(
        query.Col[int64]("product_id").EqCol(query.Col[int64]("id").Of("products"))), "has_review")
rows, _ := query.Into[Product, row](ctx, query.Select[Product](sess),
    query.Name("id"), query.Name("name"), hasReview)
```

In a joined query qualify a projected column with `Of`: `query.Col[int64]("id").Of("products").Expr()`. `query.Name("products.id")` is an error (names are checked against the model). A joined table's column the model has no field for is `query.RawExpr("reviews.rating")`.

## Set operations, locking, DISTINCT ON

```go
cheap := query.Select[Product](sess).Filter(query.Col[float64]("price").Lt(50))
books := query.Select[Product](sess).Filter(query.Col[string]("category").Eq("books"))
combined, _ := cheap.Union(books).OrderBy(query.Asc(query.Col[string]("name"))).All(ctx) // + UnionAll (keeps dups)
both, _ := cheap.Intersect(books).All(ctx) // + Except / IntersectAll / ExceptAll
```

Compound arms must share the same column shape; the receiver's `OrderBy`/`Limit`/`Offset`/`Distinct`/`WithCTE` apply to the whole compound, and an arm carrying its own is a build error, as is an arm that is itself a compound (chain instead: `a.Union(b).Union(c)`). A chain goes from left to right on every backend: `a.Union(b).Intersect(c)` is (a or b) and c. `Intersect`/`Except` work on SQLite/Postgres/SQL Server (a clear build error on MySQL).

- **Row locking** (Postgres/MySQL/SQL Server, inside a tx): `.ForUpdate()` / `.ForNoKeyUpdate()` (Postgres: others can still insert rows that refer to the locked one; elsewhere the same as `ForUpdate`) / `.ForShare()` / `.ForKeyShare()` (Postgres: others can still update the row, not delete it; elsewhere the same as `ForShare`), refined by `.SkipLocked()` or `.NoWait()` (one wait policy: the last call wins). `Exists` takes the lock, on the one row it finds; `Count`, `Sum`, `Avg`, `Min`, `Max` and `CountCol` with a lock are an error: lock with `Pluck` of the key and use `len`. The work-queue claim is `.OrderBy(query.Asc(query.Col[int64]("id"))).Limit(1).ForUpdate().SkipLocked().First(ctx)`. A clear build error on SQLite, or left out there when the database is opened with `liteorm.WithOptionalRowLocks(true)` (for one code base on SQLite and a server; `SkipLocked` then skips nothing and `NoWait` doesn't fail at once: a second write transaction waits where it begins, up to the busy timeout). SQL Server takes the lock as a table hint, on one table: with a join or a `FromSubquery` it is a build error, so lock each table in its own select. On a `Union` compound put the lock on the receiver, never an arm: MySQL and SQL Server lock every arm's rows; on Postgres it is a build error, so lock in a separate `ForUpdate` select or in a `FromSubquery` each arm selects from.
- **`.DistinctOn(exprs...)`** (Postgres): first row per distinct combination. It takes `query.Expr` items, as `GroupBy` does: `.DistinctOn(query.Col[string]("queue").Expr())`; pair with an `OrderBy` whose leading terms match. A clear build error elsewhere.

Each of these gates honestly on `dialect.Feature`: an unsupported dialect fails loudly at build time, never emits surprising SQL.

## CTEs and subquery sources

A FROM source can be a table, a CTE, or a derived table:

```go
// CTE: WithCTE(name, sub) then From(name)
active := query.Select[User](sess).Filter(query.Col[bool]("active").Eq(true))
rows, _ := query.Select[User](sess).WithCTE("active", active).From("active").All(ctx)

// Recursive CTE — the recursive arm refers back to the CTE name via a raw Join:
anchor := query.Select[Cat](sess).Where("id = ?", root)
recurse := query.Select[Cat](sess).Join("JOIN subtree ON cats.parent_id = subtree.id")
tree, _ := query.Select[Cat](sess).WithRecursiveCTE("subtree", anchor.UnionAll(recurse)).From("subtree").All(ctx)

// Derived table (FROM subquery) / join-on-subquery:
big, _ := query.FromSubquery[Order](sess, "r", recent).Filter(query.Col[int64]("total").Gt(1000)).All(ctx)
joined, _ := query.Select[Customer](sess).JoinSubquery(query.InnerJoin, "o", recent, "o.customer_id = customers.id").All(ctx)
```

`WithCTE`/`WithRecursiveCTE` are gated by `FeatCTE` (all backends); `WithRecursiveCTE` renders `WITH RECURSIVE` where the dialect has `FeatRecursiveKeyword` and plain `WITH` on SQL Server, so the same code is portable. `JoinSubquery`/`JoinLateral` take a typed `query.JoinKind` (`InnerJoin`, `LeftJoin`, `RightJoin`, `FullJoin`, `CrossJoin`); `CrossJoin` takes `on == ""`, the others need an ON condition, `FullJoin` is gated by `FeatFullJoin` (not MySQL), and any other value is a build error. `JoinLateral` (subquery references earlier FROM items) is Postgres-only. The subquery's placeholders renumber into the outer statement automatically.

## Window functions & scalar subqueries (projection items → Into)

Window functions and per-row scalar subqueries are projection expressions; select them into a result struct with `query.Into`, or put them in a subquery with `.ProjectExprs`, to filter on a rank: `query.FromSubquery[R](sess, "r", query.Select[Sale](sess).ProjectExprs(region.Expr(), rank)).Filter(query.Col[int64]("rank").Le(3))`. `.As(alias)` names any item; `GroupBy` takes the same item and leaves the alias out.

```go
// window: rank rows within a partition
query.Into[Sale, Ranked](ctx, query.Select[Sale](sess),
    query.Col[string]("region").Expr(),
    query.RowNumber().Over(query.NewWindow().
        PartitionBy(query.Col[string]("region").Expr()).
        OrderBy(query.Desc(query.Col[int64]("amount"))), "rank"))

// scalar subquery in SELECT (beyond IN/EXISTS), correlated via a raw Where
sub := query.Select[Order](sess).Project("count(*)").Where("orders.user_id = users.id")
query.Into[User, WithCount](ctx, query.Select[User](sess),
    query.Col[string]("name").Expr(), query.SubqueryAs(sub, "orders"))
```

Window funcs: `RowNumber`/`Rank`/`DenseRank`, `Lag`/`Lead(col, n)`, running `WindowSum`/`WindowAvg`/`WindowCount`/`WindowMin`/`WindowMax(col)`, each finished with `.Over(window, alias)`. Build the window with `query.NewWindow().PartitionBy(...Expr).OrderBy(...OrderTerm)`. Scalar subquery binds renumber into the outer statement automatically.

## Stream with Iter (early-stop closes rows)

```go
for p, err := range query.Select[Product](sess).OrderBy(query.Asc(query.Col[float64]("price"))).Iter(ctx) {
    if err != nil { return err }
    use(p)
    if done { break }   // breaking stops streaming and closes rows
}
```

The query runs when the loop starts, not when `Iter` is called, and again on each new range. The loop holds a connection while it runs; range from one goroutine.

## Raw escape hatch

`query.Raw[T]` maps rows into a struct T (use `db:"col"` tags for aliases):

```go
type catStat struct {
    Category string `db:"category"`
    Items    int64  `db:"items"`
}
stats, _ := query.Raw[catStat](ctx, sess,
    `SELECT category, count(*) AS items FROM products GROUP BY category`)
```

`query.Raw` sends the SQL as written: use the backend's placeholders (`?` on SQLite and MySQL, `$1` on Postgres, `@p1` on SQL Server). For one text on every backend use `?` markers with `query.RawWithMarkers[T](ctx, sess, sql, args...)`, and `query.ExecWithMarkers(ctx, sess, sql, args...)` for a statement without rows; a marker count other than the argument count is an error before anything is sent.

A `T` that is no row struct (a number, string, `bool`, `time.Time`, a pointer to one, a `sql.Scanner` type) reads a one-column result: `query.Raw[int64](ctx, sess, "SELECT ...")` → `[]int64`; several columns are an error. By default a result column without a field is discarded and a field without a column stays zero; with `liteorm.WithStrictScan(true)` on the DB both are errors for `Raw` into a struct, `Into` and whole-model reads (after `Project`, only the first). NULL into a plain `bool`/`string`/`int64`/`time.Time` is always an error: use a pointer or `sql.Null*`. For a single column of a typed query, use `query.Pluck[T, V](ctx, b, col)` (a typed column) or `query.PluckRaw[T, V](ctx, b, "MAX(x)")` / `PluckRawFirst` (a raw expression) → `[]V` / `V`. For one row scanned by hand, `db.QueryRow(ctx, sql, args...).Scan(...)` (also on a `*Tx`).

## Repo (CRUD)

```go
repo := query.NewRepo[T](sess)
```

| Method | Notes |
| --- | --- |
| `Insert(ctx, *v)` | A single integer PK is database-assigned: left out of the insert whatever its value, unless tagged `noauto`, or set and tagged `omitzero` or in a gorm-tagged model. A zero value of a field with `default:` and `omitzero` (or `default:` in a gorm tag) stores the default, which `v` then holds, as `orm`'s `Create` does; a pointer, a `sql.Null` type or `omitzero:false` stores the zero (all inserts of the Repo; updates store zeros). Generated PK read back into v via RETURNING (or LastInsertId); every part of a composite key is written, except an unset part with an explicit autoincrement tag: the database generates it and it is read back (an error on SQLite). So does an autoincrement column outside the key. A nil `*v` is an error for Insert/Upsert/Update. Writes creatable columns only: `readonly`, gorm `->`/`<-:false`/`<-:update` fields are left to their DB default (same for InsertMany/Upsert). |
| `InsertMany(ctx, vs)` | Bulk: pgx CopyFrom where available (not for a Postgres column of a type without a binary form in pgx, such as `money`), else chunked multi-row VALUES. All or nothing on a `*liteorm.DB` (several chunks run in one transaction); inside a tx, the caller commits. Does NOT read PKs or server-computed defaults back; constant defaults are stored in the elements. Rows that leave out different columns (some with a set key or `now()`-default field, some without) take a statement per run of alike rows, no COPY: sort or fill them for a large load. |
| `Upsert(ctx, *v, query.OnConflict("col").DoUpdate("c2","c3"))` | Conflict columns must be written by the insert: a database-assigned PK is an error, so use a natural unique key, or tag the PK `noauto`. DoUpdate optional (defaults to the inserted columns that are updatable, without the conflict columns, the `autocreatetime` columns and the primary key: the row keeps its key; naming a database-assigned key in DoUpdate errors, one you assign yourself is changed by it, and isn't read back into `v` otherwise; a DoUpdate col that is not both creatable and updatable errors); `.DoNothing()` ignores the conflict (portable INSERT OR IGNORE). On a soft-delete model whose conflict columns are a unique index's, targets live rows only (`ON CONFLICT (cols) WHERE deleted_at IS NULL`), unless the index is declared `includedeleted`: then a deleted row conflicts and is updated (the default update list revives it). An upsert that did nothing leaves the PK as it was. `.Set(assignments...)` stores something else than the inserted value: `n.ToRaw("? + ?", n, n.Proposed())` with `n := query.Col[int64]("n")` is stored + inserted on every backend (never write `EXCLUDED`/`VALUES()`/bare names); only the columns of `Set` and `DoUpdate` change, one in both is an error. `.Filter(at.Lt(cutoff))` updates the existing row only when it meets the predicates (typed columns = the existing row; in `RawPredicate` pass columns as args: `RawPredicate("? < ?", ver, ver.Proposed())`), else `liteorm.ErrNoRows` and nothing written; the row stays locked in the transaction, so read the winner there. The update must make the condition false (put `created_at` in `DoUpdate`), or every caller gets the row. MySQL/MariaDB: `ErrUnsupported`; `UpsertMany`, `DoNothing` and an empty Filter refuse it. Repeats its statement after a deadlock on a `*liteorm.DB`, as `InsertIfAbsent` does; `UpsertMany` doesn't. |
| `InsertIfAbsent(ctx, *v, "url")` | Insert unless a row with those unique columns is there; returns `inserted bool` (orm: `CreateIfAbsent`). Nothing is read back when it is there. Repeats its statement after a deadlock on a `*liteorm.DB`; in a transaction returns `ErrDeadlock`, so wrap that in `TransactionRetry`. |
| `UpsertMany(ctx, vs, oc)` | Bulk `Upsert` in multi-row statements, all or nothing like `InsertMany`; `.DoNothing()` = bulk insert that skips existing rows. No PKs read back. Two rows with the same conflict values in one call fail on Postgres/SQL Server: merge them first. |
| `InsertManyIfAbsent(ctx, vs, "url")` | Bulk `InsertIfAbsent`: skips the rows that exist and returns how many it stored (not which), all or nothing, no PKs read back (orm: `CreateManyIfAbsent`). |
| `Find(ctx, preds...)` | All rows matching the typed predicates. |
| `Get(ctx, id)` | By primary key; `ErrNoRows` if missing. |
| `Update(ctx, *v)` | Writes the updatable non-key columns (no primary-key column, not `readonly`, gorm `->`/`<-:false`/`<-:create`), keyed by PK. `ErrNoRows` when no row has the key; rewriting a row with its current values succeeds. |
| `Delete(ctx, id)` | Hard delete by PK. `ErrNoRows` when no row has the key. |

```go
_ = repo.Upsert(ctx, &p, query.OnConflict("name").DoUpdate("stock", "price"))
_ = repo.Upsert(ctx, &seen, query.OnConflict("url").DoNothing()) // first writer wins; dups skipped
```

## Multi-row UPDATE / DELETE

The Repo writes one row by PK; `query.Update[T]` / `query.Delete[T]` write **many by condition**. `Set(assignments...)`, `Where`/`Filter`, then `Exec(ctx) (int64 affected)` or `Returning(ctx) ([]T)` (the changed rows, via RETURNING/OUTPUT — errors on MySQL). `Update` also has `ReturningChanges(ctx) ([]query.Change[T])`, each row `Before` and `After` in one statement (SQL Server and Postgres 18+, `dialect.FeatReturningOld`; `ErrUnsupported` elsewhere). `query.Delete` is a hard delete on every model; soft-delete by condition with `orm.NewRepo[T](sess).Where(...).DeleteMatching(ctx)`. A **WHERE-less write is refused**, as is one whose typed filters all match every row (use `Where("1 = 1")` to mean every row); the error wraps `query.ErrUnfilteredWrite`.

Assignments come from the typed column: `query.Col[V]("c").To(v)` (codec applied, as in an insert), `.ToNull()`, `.ToRaw("raw", args...)` (a column token among args is its name, valued as before the statement: `total.ToRaw("? * ?", qty, price)`), `.Inc(n)`, `.Dec(n)`. All are checked before any SQL runs: a column updates write (a primary key, `readonly` and gorm `<-:create` are refused; `.Unvalidated()` assigns one on purpose), `V` that fits the field's type, a numeric field for `Inc`/`Dec`, and for `ToNull` (and a nil `To`) a field that can hold NULL: pointer, `sql.Null*`/Scanner, slice, map. A plain field takes it on a handle with `liteorm.WithNullAsZero(true)` or when tagged `default:null`, unless `notnull`; never a key. The same in an upsert's `OnConflict(…).Set(…)`.

```go
n, _ := query.Update[Product](sess).Set(query.Col[bool]("active").To(false)).Filter(query.Col[int64]("stock").Eq(0)).Exec(ctx)
_, _ = query.Update[Product](sess).Set(query.Col[int64]("view_count").Inc(1)).Filter(query.Col[int64]("id").Eq(id)).Exec(ctx) // atomic col = col + 1
rows, _ := query.Update[Product](sess).Set(query.Col[int64]("stock").ToRaw("stock + ?", 100)).Where("category = ?", "x").Returning(ctx)
del, _ := query.Delete[Product](sess).Filter(query.Col[string]("category").Eq("legacy")).Exec(ctx)
```

`.Table("events_2024")` on `Update`/`Delete` writes another table with the columns of `T` (`Select` has `.From(name)`): one identifier, no schema. A typed column `Of("events")`, `T`'s own table, follows to it, after `.From(name)` too; raw SQL text doesn't. When the own table is read as well (a join, a query around this one), the column is that table's.

`From(source)` adds a correlated `UPDATE … FROM` (set columns from another table / a `VALUES` list — the "set many rows to different values" pattern). Gated by `FeatUpdateFrom` (Postgres/SQLite/SQL Server; MySQL errors). `Inc`/`Dec`, a column passed to `ToRaw`/`Where` and `Returning` mean the written table's columns; in `Filter` qualify with `.Of("people")` when the source has the name too. To read other rows of the written table use `From("(SELECT * FROM people) AS other")`, not `From("people AS other")`, a build error on SQL Server, which would take it for the rows to write. Correlated DELETE: scope with a subquery predicate (`InSubquery`/`Exists`).

## INSERT … SELECT

`query.InsertFrom[T](sess, source)` inserts a row of `T` for each row of `source`, any `Select[S]` (filters, joins, `GroupBy`, order, limit, CTE, set operations, `FromSubquery`, `T`'s own table), in one statement. Use it instead of reading rows and inserting them in a loop.

```go
n, err := query.InsertFrom[Work](tx, query.Select[Network](tx).Filter(active.Eq(true))).
	Set(
		kind.To("network"),         // a value, stored as an insert of T stores the field
		resourceID.ToRaw("?", id), // a column of the SOURCE (Network.id), passed as an argument
		dueAt.ToRaw("now()"),      // SQL of the database
	).
	OnConflict(query.OnConflict("kind", "resource_id").DoNothing()). // optional
	Exec(ctx) // rows inserted; or Returning(ctx) ([]T), not on MySQL/MariaDB
```

- The left side of an assignment is a column of `T`, the columns among `ToRaw`'s arguments are the source's. Errors before running: no `Set`, an unknown column on either side, a column twice, `Inc`/`Dec`, a column an insert doesn't write (`readonly`, a database-assigned key without `omitzero`; `.Unvalidated()` overrides).
- A column not named gets the TABLE's default or NULL, never Go's zero value, and `omitzero`/`default:` tags and `autocreatetime`/`autoupdatetime` stamps play no part: name `created_at` yourself. A named zero value is stored as it is, except a 0 for an auto-increment key on MySQL/MariaDB, which gets the next number, as a NULL from an expression does there and on SQLite (`ErrNotNull` on Postgres and SQL Server).
- The assignments replace the source's select list: `Project` has no effect, `Distinct` applies to the assigned values. Soft-deleted rows of the source are included; filter them.
- `DoNothing` leaves out rows that meet an existing row or an earlier one of the statement. Conflict columns must be in `Set`; none at all (`OnConflict()`: any unique key) on every backend but SQL Server.
- `OnConflict("k").DoUpdate("total")`, `.Set(n.ToRaw("? + ?", n, n.Proposed()))` and `.Filter(...)` update the existing row as in `Upsert`; `DoUpdate` columns must be in the insert's `Set`. `Exec` counts inserted plus updated rows; a row that fails `Filter` is skipped without an error (`ErrUnsupported` on MySQL/MariaDB). Two source rows with one conflict key: error on Postgres/SQL Server, so `GroupBy` the key.

## Pitfalls

- An unknown column in a `Filter` predicate is a build-time error, but a `Where("...")` raw fragment is not checked — typos in raw SQL fail at the DB.
- In a raw fragment, `RawWithMarkers` and `ExecWithMarkers`, every `?` outside a string literal, quoted identifier or comment is a marker. On MySQL/MariaDB a backslash escapes inside `'…'` and `"…"` (`'it\'s ?'` is one literal), unless the session's `sql_mode` has `NO_BACKSLASH_ESCAPES`, which `mysql.Open` reads once (`dialect.FeatBackslashEscapes`): set the mode via the server config or the DSN `sql_mode` parameter, never a later `SET SESSION`. A doubled quote (`'it''s ?'`) reads the same everywhere. Write the `?` of an operator twice: `Where("data ?? ?", "k")`, `??|`, `??&` for Postgres's `jsonb` operators. In `query.Raw` it is a single `?`.
- `query.JSON(col)` on a field that can't hold JSON (an integer, a time, a `[]string`) and `query.Array[E](col)` on a field that is no array of `E` are build errors; `.Unvalidated()` on either waives the check.
- `query.Repo.Delete` and the JSONB/array operators differ from the orm front-end's soft delete — see the orm-models and pitfalls skills.
- A read without rows returns an empty, non-nil slice (`All`, `Find`, `Into`, `Pluck`, `Raw`, `Returning`, …), `[]` in JSON; with an error it is nil. Test `len(rows) == 0`.
- `query.Raw[T]` of a scalar `T` takes a one-column result; inside a typed query use `query.Pluck` / `query.PluckRaw` (they scan into `[]V`).

## Deeper

- Guide: [../../docs/guides/query.md](../../docs/guides/query.md)
- API: https://pkg.go.dev/liteorm.org/query
