# Reading data

This page covers the read half of the [query builder](query.md): typed predicates, boolean composition, ordering, pagination, and the terminals that run a `SELECT` and hand you rows. It starts from `query.Select[T](sess)` and the `Product` model introduced on the [hub page](query.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## Typed predicates

The heart of the builder is `Filter`, which takes one or more typed, column-validated predicates. Build a predicate from a typed column token — `query.Col[V]("name")` — and an operator. The value type `V` is checked at compile time, and the column name is validated against your model's schema when the query runs (an unknown column is a clear error, never silent SQL).

```go
hot, err := query.Select[Product](db).
	Filter(
		query.Col[string]("category").Eq("electronics"),
		query.Col[float64]("price").Gt(50),
	).
	OrderBy(query.Desc(query.Col[float64]("price"))).
	All(ctx)
```

Multiple predicates passed to `Filter` — or stacked across several `Filter` calls — are joined with `AND`.

### The operators

| I want… | Predicate |
| --- | --- |
| equality / inequality | `.Eq(v)` `.Ne(v)` |
| ordering comparisons | `.Gt(v)` `.Ge(v)` `.Lt(v)` `.Le(v)` |
| pattern match (raw pattern) | `.Like("%pro%")` |
| literal substring (wildcards escaped) | `.HasPrefix("foo")` `.HasSuffix(".go")` `.Contains("ab")` |
| set membership | `.In(a, b, c)` `.NotIn(a, b)` |
| NULL tests | `.IsNull()` `.IsNotNull()` |
| column vs column | `.EqCol(query.Col[V]("x").Of("t"))` |
| IN a subquery | `.InSubquery(sub)` `.NotInSubquery(sub)` |

`HasPrefix`/`HasSuffix`/`Contains` escape every wildcard in the needle (`%`, `_`, and the `[` that opens a character class on SQL Server) so it matches literally — the safe way to do a prefix/suffix/contains search on user input, where `.Like` would treat those characters as wildcards. They render `col LIKE ? ESCAPE '~'` and are portable across all four backends. The `.InSubquery` / `.EqCol` forms belong to [joins & subqueries](query-joins.md).

On SQLite, `query.Match(col, q)` adds the `MATCH` operator for FTS5 / spellfix1 / sqlite-vec virtual tables (see [SQLite search](sqlite-search.md)); it composes in `Filter` like any predicate but is rejected at build time on other dialects. Typed JSON/JSONB and array predicates come from `query.JSON(...)` and `query.Array[E](...)` — see [Postgres features](postgres.md).

### The value type

`V` must fit the type of the field the column maps to; `query.Col[string]("active")` on a `bool` field is an error before any SQL runs, on every backend. A pointer or `sql.Null*` type counts as the type it wraps, on either side, and a named type as its underlying kind. Any integer type fits an integer field whatever its width or sign, and an integer fits a float field, though a float doesn't fit an integer field. Not checked are `query.Col[any]`, a type that implements `driver.Valuer` or `sql.Scanner` (on either side, so `query.Col[string]` works on a `uuid.UUID` field), the operand of `Like` and the other pattern operators, `IsNull`, `EqCol` and `InSubquery`, and a column marked `.Unvalidated()` or qualified with another table. On a field with a [codec](field-codecs.md#notes) `V` is compared with the field's Go type, and the value is encoded before it is compared.

### Waiving column validation

A predicate's column is checked against your model's fields — a typo is a build-time error. For a column that exists on the underlying table but isn't a model field (a virtual table's HIDDEN constraint columns, the implicit `rowid`/`oid`), chain `.Unvalidated()` to skip only that check; the column stays typed and dialect-quoted:

```go
query.Col[int]("scope").Unvalidated().Le(2) // renders "scope" <= ?
```

`.Unvalidated()` composes everywhere a typed column is accepted: the operators, `Expr`, `Asc`/`Desc`, `Pluck`, the aggregates (`SumAs`…, `Sum`…), window functions and window ordering, and `InSubquery`. So does `.Of("t")`, which qualifies the column as `"t"."col"` in every one of those positions — useful for a column of a joined table. Validation still checks the bare column name against the query's model, so a joined table's column that isn't also on the model needs both: `query.Col[string]("title").Of("posts").Unvalidated()`.

## Combining predicates: And / Or / Not

`Filter`'s top-level `AND` covers the common case. For anything richer, compose explicitly with `query.And`, `query.Or`, and `query.Not`, which nest to any depth:

```go
mixed, err := query.Select[Product](db).
	Filter(query.Or(
		query.Col[string]("category").In("books", "home"),
		query.Col[string]("name").Like("%Pro%"),
	)).
	OrderBy(query.Asc(query.Col[string]("name"))).
	All(ctx)
```

`query.Not(p)` negates a single predicate. Each group is parenthesized, so `query.Or(...)` stays atomic when it's `AND`-joined with your other conditions. A raw `Where`, `Having` or `orm.LoadWhere` fragment stays one condition too: `Where("name = ? OR name = ?", a, b)` is put in parentheses next to any other condition, the soft-delete scope included.

A predicate is a value: keep it in a variable, pass it to a function, and use it in several statements, a select and the update of the same rows for example. [`query.RawPredicate("…", args...)`](query-raw.md#a-raw-condition-as-a-predicate) makes one of a condition written in SQL.

A list of predicates built at run time may be empty. `query.Or()` of nothing matches no row (it renders `1=0`), and `query.And()` of nothing matches every row (`1=1`), the identities of `OR` and `AND`, as `In()` of an empty list matches no row and `NotIn()` of one matches every row. An `Update` or `Delete` whose filters all match every row this way is refused like a WHERE-less write (see [writing data](query-writing.md#multi-row-update-and-delete)), so an empty filter list never rewrites the whole table.

## Ordering and pagination

`OrderBy` takes typed terms — `query.Asc(col)` / `query.Desc(col)`, each validated against the model and quoted by the dialect — and raw ones, `query.RawOrderTerm("...")`, the escape hatch for a collation or a function, emitted verbatim; terms compose in call order. `Limit` and `Offset` page the result. Each works on its own on every backend: `Offset` without `Limit` skips rows (on SQLite and MySQL, whose `OFFSET` must follow a `LIMIT`, the query renders the largest `LIMIT`), and `Limit(0)` returns no rows. A negative limit or offset is a build error.

```go
page, err := query.Select[Product](db).
	Filter(query.Col[bool]("active").Eq(true)).
	OrderBy(query.Desc(query.Col[float64]("price")), query.Asc(query.Col[string]("name"))).
	Limit(20).
	Offset(40).
	All(ctx)

// raw escape hatch, for an ordering the typed form can't express:
byLength, _ := query.Select[Product](db).OrderBy(query.RawOrderTerm("length(name) DESC")).All(ctx)
```

### Where NULLs sort

A NULL sorts as the smallest value on every backend: first under `Asc`, last under `Desc`. To place it yourself, chain `NullsFirst()` or `NullsLast()` on the term:

```go
// soonest due first, tasks with no due date at the end
query.Asc(query.Col[time.Time]("due_at")).NullsLast()
```

SQLite, MySQL and SQL Server already sort NULL as the smallest value, so the default needs no extra SQL there. Postgres sorts it as the largest, so on Postgres the term carries `NULLS FIRST` or `NULLS LAST` when the column can hold a NULL: the model's field accepts one (a pointer, a slice, a map, a `sql.Null` type or another `Scanner`) and isn't tagged `notnull`. A field that can't read one, like a plain `string`, `int64` or `bool`, a `notnull` column and the primary key get no clause, so an ordinary index on the column serves the order. This is about the default order only: `NullsFirst()` and `NullsLast()` place the NULLs of any column but the primary key, whatever its field and tag. The tag and the type of the field count only for the rows of the model's own table: a column of a joined table, every column in a query with a right or full join, and an item of the select list that has the name of a column, as `RawExpr("boss_age AS age")` has, may be NULL and sort as said above. `AutoMigrate` builds the model's indexes by the same rule: on Postgres an indexed column that can hold a NULL is `NULLS FIRST` in the index, which serves `Asc` read forward and `Desc` read backward, so paging by a nullable indexed column reads only the page (see [NULLs in index order](indexes-constraints.md#nulls-in-index-order)). An index you create by hand needs the same placement, `CREATE INDEX … (due_at NULLS FIRST)`, and an explicit placement other than the default (`Asc(…).NullsLast()`) needs an index of its own, which the index options [`nullsfirst` and `nullslast`](indexes-constraints.md#choosing-the-place-of-nulls) declare.

LiteORM takes `notnull` at its word, while `AutoMigrate` doesn't add the constraint to a column that exists and adds a new column to an existing table without it, unless the column has a default. If the live column has NULLs all the same, Postgres sorts them last under `Asc` and first under `Desc`; chain `NullsFirst()` or `NullsLast()` to place them.

MySQL and SQL Server have no `NULLS` clause, so an explicit placement other than the default sorts there by a `CASE WHEN … IS NULL` key ahead of the column. For a name that the select list gives with AS, that key repeats the expression of the item (one with arguments can't be repeated: with the name of a column it is a build error, so give it another name or write the order in a `RawOrderTerm`). SQL Server lets a `DISTINCT` or compound query order only by its select list, so there such a placement fails in one. `NullsFirst` and `NullsLast` on a `RawOrderTerm` are a build error: write the placement in the expression.

## One builder, several queries

A clause method changes the builder it is called on and returns that same builder, so a condition added to it stays for the next terminal. This differs from the [views of an `orm.Repo`](scopes.md), which are copies. To run variants of one query, build each from a function:

```go
inStock := func() *query.SelectBuilder[Product] {
	return query.Select[Product](db).Filter(query.Col[int64]("stock").Gt(0))
}
cheap, err := inStock().Filter(query.Col[float64]("price").Lt(10)).All(ctx)
total, err := inStock().Count(ctx)
```

## Terminals: All, First, Count, Exists

`.All(ctx)` returns `[]T`. When no row matches it is an empty slice, not nil, so it is `[]` in JSON; test it with `len(rows) == 0`. The same holds for every read that returns a slice: `Into`, `Pluck`, `Raw`, `Returning` and the `Find` of both repositories among them. With any error the slice is nil, including one that ends the read after some rows arrived. Three more terminals round out the common reads:

- `.First(ctx)` returns the first matching row, or `liteorm.ErrNoRows` if there are none. It runs the query with `LIMIT 1` and leaves the builder unchanged, so the same builder can go on to `All`, `Count` or any other terminal.
- `.Count(ctx)` returns the matching row count as `int64`, ignoring order/limit/offset. With a row lock it is an error, as are `Sum`, `Avg`, `Min`, `Max` and `CountCol`: see [locking and counting](concurrency.md#locks-with-exists-and-count).
- `.Exists(ctx)` returns a `bool`, ignoring order/limit/offset. It runs `SELECT 1 … LIMIT 1`, so the database can stop at the first matching row. With `ForUpdate` or `ForShare` it locks that row.

```go
cheapest, err := query.Select[Product](db).
	Filter(query.Col[int64]("stock").Gt(0)).
	OrderBy(query.Asc(query.Col[float64]("price"))).
	First(ctx)
if errors.Is(err, liteorm.ErrNoRows) {
	// nothing in stock
}

inStock, _ := query.Select[Product](db).Filter(query.Col[int64]("stock").Gt(0)).Count(ctx)
anyInactive, _ := query.Select[Product](db).Filter(query.Col[bool]("active").Eq(false)).Exists(ctx)
```

For a large result set you'd rather not hold in memory, `.Iter(ctx)` streams rows lazily — see [streaming & aggregates](query-streaming.md).

## See also

- [Joins & subqueries](query-joins.md) — pulling in other tables and correlating with `IN` / `EXISTS`.
- [Streaming & aggregates](query-streaming.md) — `Iter`, `Pluck`, `GroupBy`, and the aggregate terminals.
- [Writing data](query-writing.md) — inserts, upserts, and multi-row `Update`/`Delete`.
- [Errors](errors.md) — `ErrNoRows` and the other normalized errors.
- [Transactions](transactions.md) — running these reads inside a tx.
