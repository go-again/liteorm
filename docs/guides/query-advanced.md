# Advanced SQL

This is the part of the [query builder](query.md) that covers the larger SQL shapes: common table expressions and recursive CTEs, window functions, set operations, `DISTINCT ON`, row locking, and scalar subqueries — all typed, all column-validated, all rendered for the backend you're on. Every one of these gates *honestly*: on a dialect that can't do it, you get a clear build-time error, never surprising SQL. This page builds on [reading data](query-reading.md) and [joins & subqueries](query-joins.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## CTEs and recursive CTEs

`WithCTE(name, sub)` prepends a common table expression; reference it as the FROM source with `From(name)`:

```go
active := query.Select[User](db).Filter(query.Col[bool]("active").Eq(true))
rows, err := query.Select[User](db).
	WithCTE("active_users", active).
	From("active_users").
	Filter(query.Col[int64]("age").Gt(18)).
	All(ctx)
```

`WithRecursiveCTE(name, sub)` builds a **recursive CTE** — the recursive arm refers back to the CTE name (via a raw `Join`), and the two arms are combined with `UnionAll`. This is how you walk a tree or graph in one round trip:

```go
anchor := query.Select[Category](db).Filter(query.Col[int64]("id").Eq(rootID))
recurse := query.Select[Category](db).Join("JOIN subtree ON categories.parent_id = subtree.id")
subtree, err := query.Select[Category](db).
	WithRecursiveCTE("subtree", anchor.UnionAll(recurse)).
	From("subtree").
	OrderBy(query.Asc(query.Col[int64]("id"))).
	All(ctx) // the root and all its descendants
```

The same code runs on all four backends: it renders `WITH RECURSIVE` on SQLite, Postgres and MySQL (the dialects with `FeatRecursiveKeyword`) and a plain `WITH` on SQL Server, whose recursive CTEs take no keyword. Keep the recursive arm within what every backend accepts — a `UNION ALL` of an anchor and an inner join back to the CTE — and it stays portable.

### Reading another table

`From(name)` takes the name of a table too, one with the columns of `T`, such as an archive. For writes that is [`Table(name)`](query-writing.md#writing-another-table).

A typed column qualified with `T`'s own table, `query.Col[int64]("id").Of("events")`, is then one of the table you named, in every clause and in the subqueries of a condition. Two things to know:

- When the own table is read as well, by a join or by a query around this one, the column is that table's, as SQL has it. So `From("events_2024")` joined with `events` still tells the two apart.
- Where a subquery on the same model has a `From` of its own, either table could be meant. The column is sent as it is and the database refuses it: write `Of("events_2024")`. The same goes for a query that is built into another one: a CTE's body, a derived table, a lateral join, a further arm of a `Union`.

CTEs are gated by `FeatCTE` — every backend supports them — and a CTE body may have a different row type than the enclosing query, so its placeholders renumber into the outer statement automatically.

## Window functions

Window functions are *projection expressions*: you select them into a result struct with [`Into`](query-streaming.md). A window function is built from a function, an `Over(...)` spec (`PartitionBy` + `OrderBy`), and a result alias:

```go
type Ranked struct {
	Region string
	Amount int64
	Rank   int64 `db:"rank"`
}
ranked, err := query.Into[Sale, Ranked](ctx,
	query.Select[Sale](db),
	query.Col[string]("region").Expr(),
	query.Col[int64]("amount").Expr(),
	query.RowNumber().Over(
		query.NewWindow().
			PartitionBy(query.Col[string]("region").Expr()).
			OrderBy(query.Desc(query.Col[int64]("amount"))),
		"rank"))
```

The functions: ranking `RowNumber()` / `Rank()` / `DenseRank()`, offset `Lag(col, n)` / `Lead(col, n)`, and running aggregates `WindowSum` / `WindowAvg` / `WindowCount` / `WindowMin` / `WindowMax(col)`. Each is finished with `.Over(window, alias)`, and the window is `query.NewWindow().PartitionBy(...Expr).OrderBy(...term)`. Window functions render on all four backends. A window orders NULLs as a query does, [smallest first](query-reading.md#where-nulls-sort), and `WindowAvg` and `WindowSum` compute as `Avg` and `Sum` [do](query-streaming.md#whole-set-aggregates).

## Scalar subqueries

`SubqueryAs(sub, alias)` puts a subquery in the SELECT list as a single per-row value — the typed answer to a computed column beyond `IN`/`EXISTS`. The subquery must select one column and yield at most one row; correlate it with a raw `Where` referencing the outer table, and its bind parameters renumber into the outer statement automatically:

```go
type WithCount struct {
	Name       string
	OpenOrders int64 `db:"open_orders"`
}
openByUser := query.Select[Order](db).Project("count(*)").
	Where("orders.user_id = users.id AND orders.status = ?", "open")
rows, err := query.Into[User, WithCount](ctx,
	query.Select[User](db),
	query.Col[string]("name").Expr(),
	query.SubqueryAs(openByUser, "open_orders"))
```

## A typed select list for a subquery

`Into` runs a query, so it can't give a select list to one that another query reads. `ProjectExprs` can: it takes the same expressions, checked against the model and quoted by the dialect, and works in a derived table, a CTE, an `IN` subquery and an arm of a set operation. The best three scores of each game, whoever has them:

```go
type Placed struct {
	User  string `db:"user_name"`
	Game  string
	Place int64
}
user, game, points := query.Col[string]("user_name"), query.Col[string]("game"), query.Col[int64]("points")

ranked := query.Select[Score](db).ProjectExprs(
	query.RawExpr("lower(?)", user).As("user_name"),
	game.Expr(),
	query.RowNumber().Over(query.NewWindow().PartitionBy(game.Expr()).OrderBy(query.Desc(points)), "place"))

best, err := query.FromSubquery[Placed](db, "ranked", ranked).
	Filter(query.Col[int64]("place").Le(3)).
	All(ctx)
```

- `Expr.As(alias)` names an expression, for the query around it to read. A column without one keeps its own name.
- `RawExpr(sql, args...)` takes a `?` for each argument, on every backend. A column among them is written as its name, checked and quoted, and qualified when the query has a join; anything else is bound. The database may need to be told the type of a bound value: `query.RawExpr("CAST(? AS BIGINT)", n)`.
- The same expression can go into `GroupBy`, which leaves its alias out: `day := query.RawExpr("date(?)", at).As("day")`, then `ProjectExprs(day, …).GroupBy(day)`. A bound value isn't allowed there.
- Calls of `ProjectExprs` and `Project` add up, in the order of the calls. `Into` and `Pluck` have a select list of their own and leave this one out.

## Set operations

Combine two compatible selects (same column shape). `Union` removes duplicate rows; `UnionAll` keeps them. The receiver's `ORDER BY`, `LIMIT`, `OFFSET`, `DISTINCT` and `WITH` apply to the whole compound:

```go
cheapElectronics := query.Select[Product](db).Filter(query.And(
	query.Col[string]("category").Eq("electronics"),
	query.Col[float64]("price").Lt(50),
))
allBooks := query.Select[Product](db).Filter(query.Col[string]("category").Eq("books"))

combined, err := cheapElectronics.Union(allBooks).OrderBy(query.Asc(query.Col[string]("name"))).All(ctx)
```

`Intersect` (rows in both) and `Except` (rows in the first but not the second) round out the operators, each with an `…All` variant that keeps duplicates:

```go
both, _ := a.Intersect(b).All(ctx)  // + IntersectAll
only, _ := a.Except(b).All(ctx)     // + ExceptAll
```

Each one applies to the result of those before it, so `a.Union(b).Intersect(c)` returns the rows of `a` and `b` that are in `c` too. In SQL without parentheses that depends on the database: SQLite goes from left to right, while Postgres and SQL Server apply an `INTERSECT` first. The builder adds the parentheses there. For another order put the inner part in a `FromSubquery`: `a.Union(query.FromSubquery[Product](db, "x", b.Intersect(c)))`.

`INTERSECT` / `EXCEPT` are supported on SQLite, Postgres, and SQL Server; on MySQL they raise a clear build error, since the MySQL dialect doesn't enable them. An arm contributes only its `SELECT … WHERE … GROUP BY … HAVING`: an arm that carries its own `ORDER BY`, `LIMIT`, `OFFSET`, row lock or `WITH` is a build error rather than having it silently dropped. Apply them to the receiver, which applies them to the whole compound (a CTE declared on the receiver is visible to every arm). An arm that is itself a compound is a build error too: chain the arms on the receiver, `a.Union(b).Union(c)`, or select from the inner compound with `FromSubquery`. A row lock on the whole compound works on MySQL only; see [pessimistic locking](concurrency.md#pessimistic-locking).

`Into`, `Pluck` and `PluckRaw` on a compound read their expressions of the rows of the whole compound: `query.Pluck(ctx, a.Union(b), name)` returns the name of each row that `a.Union(b)` finds. `Distinct` and `DistinctOn` then choose among those values: `query.Pluck(ctx, a.UnionAll(b).Distinct(), name)` returns each name once, whichever arm it comes from. When an arm has a select list of its own, from `Project`, the expressions replace the receiver's list only, so both lists have to match.

With `All`, `First`, `Iter` and `Count`, `Distinct` covers whole rows: `a.UnionAll(b).Distinct()` returns each row once, as `a.Union(b)` does. Like `OrderBy` it applies to the compound wherever it stands in the chain, so `a.Distinct().UnionAll(b)` is the same query. To remove only the duplicates of `a`, make it a further arm, `b.UnionAll(a.Distinct())`, or a derived table, `query.FromSubquery[Product](db, "a", a.Distinct()).UnionAll(b)`.

## DISTINCT ON (Postgres)

`Distinct()` adds plain `SELECT DISTINCT`. On Postgres, `DistinctOn(cols...)` keeps the first row of each distinct combination of the given typed columns — pair it with an `OrderBy` whose leading terms match to choose *which* row:

```go
// the latest event per kind
latest, err := query.Select[Event](db).
	DistinctOn(query.Col[string]("kind").Expr()).
	OrderBy(query.Asc(query.Col[string]("kind")), query.Desc(query.Col[int64]("seq"))).
	All(ctx)
```

`DistinctOn` raises a clear build error on the dialects that don't support it.

## Row locking

On Postgres, MySQL and SQL Server a select inside a transaction can lock the rows it reads: `ForUpdate()`, `ForNoKeyUpdate()`, `ForShare()`, `ForKeyShare()`, and `SkipLocked()` / `NoWait()` for a work queue or a fail-fast read. SQLite has no row locks: it raises a build error, or runs the query without the lock when the database is opened with [`WithOptionalRowLocks`](concurrency.md#code-that-also-runs-on-sqlite). SQL Server raises one for a lock on a query with a join. `Exists` locks the row it finds; `Count` and the other aggregates refuse a lock. See [pessimistic locking](concurrency.md#pessimistic-locking) for the rules and [a work queue with SkipLocked](concurrency.md#a-work-queue-with-skiplocked) for the classic claim loop.

## When the builder stops

For SQL beyond even these — a construct the typed API doesn't model — `query.Raw[T]` runs your hand-written statement and scans the rows into a struct. See [raw SQL](query-raw.md).

## See also

- [Streaming & aggregates](query-streaming.md) — `Into`, the projection `Expr`s, and grouped aggregates that window functions build on.
- [Joins & subqueries](query-joins.md) — derived tables and `LATERAL` joins.
- [Concurrency & locking](concurrency.md) — pessimistic vs optimistic patterns and `TransactionRetry`.
- [Transactions](transactions.md) — the tx these locking reads run inside.
- [Raw SQL](query-raw.md) — the final escape hatch.
