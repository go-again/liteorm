# Joins & subqueries

Once a query reaches beyond one table, the [query builder](query.md) gives you typed joins, `IN` / `EXISTS` subqueries, and derived-table sources. This page builds on [reading data](query-reading.md) and the `Product` model from the [hub](query.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## Joins

For a join keyed by a column you control, use the typed helpers. The table identifier is quoted by the dialect; the `ON` condition is raw SQL (it spans tables) and may carry `?` markers:

```go
top, err := query.Select[Product](db).
	Distinct().
	InnerJoin("reviews", "reviews.product_id = products.id").
	Where("reviews.rating >= ?", 5).
	OrderBy(query.Asc(query.Col[int64]("id").Of("products"))).
	All(ctx)
```

The full set: `InnerJoin(table, on, args...)`, `LeftJoin`, `RightJoin`, `FullJoin` (a build error on MySQL, which has no `FULL JOIN`), `CrossJoin(table)`, and a fully raw `Join(clause, args...)` escape hatch when you want to write the whole join clause yourself.

`JoinAs(kind, alias, table, on, args...)` joins a table under another name, for a short one, or to join a table twice or with itself. The `kind` is `query.InnerJoin`, `LeftJoin`, `RightJoin`, `FullJoin` or `CrossJoin` (with `""` for `on`), and the columns of the joined table are those `Of` the alias:

```go
// everyone whose manager is in Paris
staff, err := query.Select[Employee](db).
	JoinAs(query.InnerJoin, "m", "employees", "m.id = employees.manager_id").
	Filter(query.Col[string]("city").Of("m").Eq("Paris")).
	OrderBy(query.Asc(query.Col[int64]("id").Of("employees"))).
	All(ctx)
```

The table names in `InnerJoin` and the others are plain names, so `"employees m"` is not a table with an alias but a table of that name. When the `on` shows that an alias was meant, as `m.id = …` does, the query is an error that names `JoinAs`.

`Where(frag, args...)` seen above is the raw, `AND`-joined predicate escape hatch — reach for it when a condition spans joined tables or needs SQL the typed predicates don't cover; prefer `Filter` for conditions on your own model's columns.

## Projecting columns

By default the full model column set is selected. `Project(cols...)` overrides the SELECT list with raw column expressions — most often to select a single column for an `IN`-subquery, or to pull specific columns or aggregates. `ProjectExprs(exprs...)` does the same with typed expressions, [for a query that another one reads](query-advanced.md#a-typed-select-list-for-a-subquery). For a custom result shape, `Into[T, R]` projects typed `Expr`s into a result struct `R` — see [streaming & aggregates](query-streaming.md).

In `OrderBy`, `GroupBy` and `DistinctOn` of a joined query a typed column without `Of` is the one of your own table, as if you had written `.Of("products")`, also when a joined table has a column of that name and you select it. The exception is a name that the select list gives with `AS`: after `query.SumAs(amount.Of("orders"), "total")`, `OrderBy(query.Desc(total))` orders by the sum.

Elsewhere in a joined query, qualify a column with `Of`; `query.Name("products.id")` is an error, since a name is checked against the model. A column of the joined table that the model has no field for is not checked: write it with `RawExpr`, or add `Unvalidated()` to a typed one:

```go
type rated struct {
	ID     int64
	Name   string
	Rating int
}
rows, err := query.Into[Product, rated](ctx, query.Select[Product](db).InnerJoin("reviews", "reviews.product_id = products.id"),
	query.Col[int64]("id").Of("products").Expr(),
	query.Col[string]("name").Of("products").Expr(),
	query.RawExpr("reviews.rating"))
```

## Subqueries: IN and EXISTS

Build a subquery like any other `Select`, then drop it into a predicate. Its columns are validated when it's placed in the predicate, so an error surfaces from the outer query's terminal before any SQL runs, and its bind placeholders renumber into the outer statement automatically.

For an `IN`-subquery, the inner query must select exactly one column, with `Project` or `ProjectExprs`:

```go
fiveStar := query.Select[Review](db).
	Project("product_id").
	Filter(query.Col[int64]("rating").Ge(5))

viaSub, err := query.Select[Product](db).
	Filter(query.Col[int64]("id").InSubquery(fiveStar)). // NotInSubquery too
	OrderBy(query.Asc(query.Col[int64]("id"))).
	All(ctx)
```

For an `EXISTS` / `NOT EXISTS` predicate, use `query.Exists(sub)` / `query.NotExists(sub)`. The subquery typically correlates to the outer query through a raw `Where`:

```go
anyReview := query.Select[Review](db).
	Project("1").
	Where("reviews.product_id = products.id")

reviewed, err := query.Select[Product](db).
	Filter(query.Exists(anyReview)).
	OrderBy(query.Asc(query.Col[int64]("id"))).
	All(ctx)
```

`query.Exists` (a predicate for `Filter`) is distinct from the `SelectBuilder.Exists` terminal, which executes the query and returns a `bool`.

To *project* whether a correlated subquery matches as a boolean result column (rather than filter on it), use `query.ExistsAs(sub, alias)` in `Into`. Correlate the subquery to the outer row with the typed `EqCol` — `query.Col[V]("inner").EqCol(query.Col[V]("outer").Of("table"))` — instead of a raw `Where`. It renders a portable `CASE WHEN EXISTS (...) THEN 1 ELSE 0 END`, so it scans into a `bool` on every backend, including SQL Server:

```go
hasReview := query.ExistsAs(
	query.Select[Review](db).Filter(
		query.Col[int64]("product_id").EqCol(query.Col[int64]("id").Of("products"))), "has_review")

type row struct {
	ID        int64
	Name      string
	HasReview bool
}
rows, err := query.Into[Product, row](ctx, query.Select[Product](db).OrderBy(query.Asc(query.Col[int64]("id"))),
	query.Name("id"), query.Name("name"), hasReview)
```

## Derived tables and join-on-subquery

A FROM source can also be a subquery. `FromSubquery[T](sess, alias, sub)` selects from a **derived table**, and `JoinSubquery(kind, alias, sub, on)` joins one — the subquery's placeholders renumber into the outer statement automatically:

```go
recent := query.Select[Order](db).Where("created_at > ?", cutoff)

big, err := query.FromSubquery[Order](db, "r", recent).
	Filter(query.Col[int64]("total").Gt(1000)).
	All(ctx)

withOrders, err := query.Select[Customer](db).
	JoinSubquery(query.InnerJoin, "o", recent, "o.customer_id = customers.id").
	All(ctx)
```

The `kind` is a `query.JoinKind`: `InnerJoin`, `LeftJoin`, `RightJoin`, `FullJoin` or `CrossJoin`. A `CrossJoin` takes no `on` (pass `""`) and renders no `ON`; every other kind needs one. `FullJoin` is gated by `FeatFullJoin` (SQLite, Postgres and SQL Server; a build error on MySQL), and any value outside the constants is a build error rather than SQL.

`JoinLateral(kind, alias, sub, on)` is the same, but with the `LATERAL` keyword so the subquery may reference columns of earlier `FROM` items — Postgres-only, and a clear build error elsewhere. For CTE sources (`WithCTE` / `WithRecursiveCTE`) and scalar subqueries in the SELECT list, see [advanced SQL](query-advanced.md).

### A table joined with a subquery of itself

A subquery or CTE can read the table it is joined with. Qualify the columns on both sides. In a `RawOrderTerm` or `RawExpr` too: in SQL a name alone there can mean the selected column, whichever table it comes from.

```go
rank := query.Col[int64]("rank")

// the rank of whoever comes next, for the three best
next, err := query.Pluck(ctx, query.Select[Runner](db).
	JoinSubquery(query.InnerJoin, "other", query.Select[Runner](db), "other.id = runners.next_id").
	OrderBy(query.Asc(rank.Of("runners"))).Limit(3), rank.Of("other"))
```

MySQL sorts, groups and numbers the rows of such a query by `other.rank`, because of a bug that MariaDB doesn't have. LiteORM gives the selected column an alias there (`other.rank AS _c1`), which avoids it; `Into` and `All` still read the column by its own name. A **view** of the same table has the same problem as a subquery, and since the builder can't tell a view from a table, it adds the alias in a join of tables too, where it changes nothing. Two cases it leaves to you, with an alias of your own that is no column of the table, such as `query.PluckRaw[Runner, int64](ctx, b, "other.rank AS next_rank")` or `Project("other.rank AS next_rank")`: SQL you write yourself; and such a query as the subquery of another one, in `FromSubquery`, `JoinSubquery` or `WithCTE`, whose column names the outer query reads.

## See also

- [Reading data](query-reading.md) — the predicates and terminals these joins build on.
- [Advanced SQL](query-advanced.md) — CTEs, recursive CTEs, and scalar subqueries.
- [Streaming & aggregates](query-streaming.md) — `Into` and the projection `Expr`s used above.
- [Postgres features](postgres.md) — LATERAL joins and dialect-specific predicates.
