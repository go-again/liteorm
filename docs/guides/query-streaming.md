# Streaming & aggregates

The [query builder](query.md) reads more than full-row slices: stream rows one at a time with `Iter`, pull a single column into a slice with `Pluck`, and compute whole-set or grouped aggregates without ever writing SQL by hand. This page builds on [reading data](query-reading.md) and the `Product` model from the [hub](query.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## Streaming with Iter

When a result set is large and you'd rather not hold it all in memory, use `.Iter(ctx)`. It returns an `iter.Seq2[T, error]` you range over directly; the query runs when the loop starts, rows are scanned one at a time, and they are closed when you stop — including an early `break`.

```go
n := 0
for p, err := range query.Select[Product](db).OrderBy(query.Asc(query.Col[float64]("price"))).Iter(ctx) {
	if err != nil {
		return err
	}
	fmt.Println(p.Name, p.Price)
	if n++; n == 3 {
		break // streaming stops early; rows are closed
	}
}
```

Each row is scanned through the type's cached scan plan, built by reflection once per type, so the loop doesn't re-inspect the struct — a constant-memory alternative to `All` for large scans.

On Postgres, MySQL and MariaDB the server goes on sending after a `break`, and the rest of the result is read and thrown away before the connection is free for the next statement. If you want only the first rows of a large result, say so with a `Limit`, so that the server sends no more.

The sequence is fixed when you call `Iter`, and nothing is sent until you range over it: a sequence you never range over holds no connection, and ranging over it again runs the query again. An error building the query comes out as the loop's first and only pair. While the loop runs it holds a connection, so a statement the loop body sends on the same `*liteorm.DB` needs a second one, and in a transaction or on a pinned connection it is an error until the loop ends, on every backend but SQLite, because the connection sends the rows of one query at a time. Collect the rows with `All` first, or use `FindInBatches`. Range over a sequence from one goroutine.

### All, Iter or FindInBatches

`All(ctx)` materializes every row into a slice — fine for a bounded result, wasteful for a large scan you process one row at a time. The `orm` repository has no `Iter`; its large-scan read is `FindInBatches`, which walks the table by primary-key keyset and hands your function one slice per batch, honoring the soft-delete scope and any composed scopes (see [batches](crud.md#batches-createmany-and-findinbatches)).

| I want… | Use |
| --- | --- |
| all rows of a bounded set | `All(ctx)` |
| to stream row by row on the `query` builder | `Iter(ctx)` (`iter.Seq2`) |
| to work through a large scan a page at a time on the `orm` repository | `FindInBatches(ctx, n, fn)` |

`Iter` keeps the least in memory; `FindInBatches` holds one batch at a time. Neither holds the whole result.

## Pluck a single column

To pull one column into a slice — the "give me all the emails / ids" read — use `Pluck`, which projects one typed column and scans the values directly (no full-row structs):

```go
emails, _ := query.Pluck(ctx, query.Select[User](db).Filter(active), query.Col[string]("email"))
// emails is []string, honoring the builder's filters/order/limit
```

A column whose field has a [codec](field-codecs.md) or a [time zone](declaring-models.md#a-column-in-another-time-zone) is read as the field is, for a `V` that can hold its value: the field's type, a pointer to it, a `sql.Null` of it. Any other `V` reads the stored form, such as `query.Col[string]("addr")` for a `netip.Addr` with `codec:text`, and so does an `Unvalidated()` column.

`PluckRaw[T, V](ctx, b, expr, args...)` does the same for a raw scalar expression — `MAX(x)`, `COALESCE(a, b)`, `LENGTH(t)`, `rowid` — and `PluckRawFirst` reads just the first value (`liteorm.ErrNoRows` if there are no rows).

## Distinct, GroupBy, Having

`Distinct()` adds `SELECT DISTINCT`. `GroupBy(exprs...)` groups by typed columns (`Col[V]("x").Expr()`, validated against the model and quoted by the dialect) or raw terms wrapped in `RawExpr("...")`, in call order; `Having(frag, args...)` adds a raw, `AND`-joined `HAVING` condition (the `frag` carries positional `?` markers bound by `args`). `Count` of a grouped query is the number of its groups.

```go
// SELECT DISTINCT "category" FROM "products"
categories, err := query.Pluck(ctx, query.Select[Product](db).Distinct(), query.Col[string]("category"))
```

A grouped query selects only the grouped columns and aggregates, so read it with [`Into`](#grouped-aggregates-with-into) rather than `All`: selecting every model column under `GROUP BY` is an error on Postgres, MySQL and SQL Server.

```go
type catCount struct {
	Category string `db:"category"`
	Items    int64  `db:"items"`
}

// categories with more than two products
busy, err := query.Into[Product, catCount](ctx,
	query.Select[Product](db).
		GroupBy(query.Col[string]("category").Expr()).
		Having("count(*) > ?", 2),
	query.Col[string]("category").Expr(),
	query.CountAs(query.Col[int64]("id"), "items"))
```

## Whole-set aggregates

For a whole-set aggregate, the typed terminals build `SELECT AGG(col)` over your filters and return the scalar (a result over no rows comes back as the zero value, not an error):

```go
revenue, _ := query.Sum(ctx, query.Select[Order](db).Filter(paid), query.Col[int64]("total"))
avgPrice, _ := query.Avg(ctx, query.Select[Product](db), query.Col[float64]("price")) // returns float64
cheapest, _ := query.Min(ctx, query.Select[Product](db), query.Col[float64]("price"))
```

`Sum`/`Min`/`Max` return the column's type, `Avg` returns `float64`, and `CountCol` returns `int64`. The column token's type decides the arithmetic: the average of an integer or float column keeps its fraction on every backend, and the sum of an integer column is computed in 64 bits, so a column of 32-bit integers can add up to more than one of them holds — name the column with `query.Col[int64]` to read such a sum. A column of another type, such as a decimal, is aggregated as the database does it. `Min` and `Max` of a column with a codec return its field's value, decoded, and choose it by the order of what is stored, as an `ORDER BY` does: a `codec:text` address is the first in the alphabet. `Sum` and `Avg` add up the stored numbers and return them as they are. (`.Count(ctx)` remains the row-count terminal.) A whole-set aggregate can't combine with `GroupBy` / `DistinctOn` / a set operation — use `Into` for grouped aggregates instead.

## Grouped aggregates with Into

For a **grouped** aggregate, project the grouped columns and the aggregate expressions into a result struct with `Into` — column-validated and dialect-quoted, the typed counterpart of `Raw`:

```go
type byCategory struct {
	Category string `db:"category"`
	Revenue  int64  `db:"revenue"`
}
stats, err := query.Into[Product, byCategory](ctx,
	query.Select[Product](db).GroupBy(query.Col[string]("category").Expr()),
	query.Col[string]("category").Expr(),
	query.SumAs(query.Col[float64]("price"), "revenue"))
```

The aggregate projection helpers are `SumAs`/`AvgAs`/`MinAs`/`MaxAs`/`CountAs`/`CountDistinctAs(col, alias)`; `Name("col")` projects a plain column and `RawExpr("…", args...)` is the raw escape hatch within a projection, whose `?` markers take values and typed columns. `.As(alias)` names any of them. The result struct's columns must match the projection's names and aliases; with [strict scanning](query-raw.md#strict-scanning) a mismatch is an error. `Into` is also how you select window functions, scalar subqueries, and `ExistsAs` — see [advanced SQL](query-advanced.md) and [joins & subqueries](query-joins.md). A query that another one reads gets the same list with [`ProjectExprs`](query-advanced.md#a-typed-select-list-for-a-subquery). For a fully custom shape, [`Raw`](query-raw.md) stays available.

## See also

- [Reading data](query-reading.md) — the filters and ordering these reads honor.
- [Advanced SQL](query-advanced.md) — window functions and scalar subqueries, also via `Into`.
- [Performance](performance.md) — `iter.Seq2` streaming vs batched reads.
- [Raw SQL](query-raw.md) — when the projection shape outgrows `Into`.
