# Raw SQL

The [query builder](query.md) covers a wide surface, but when you need SQL it doesn't model — an engine-specific construct, a query hint, a hand-tuned statement — drop to `query.Raw[T]`. It runs your SQL with bound args and scans the rows into a struct type `T`. This is the deliberate escape hatch, not a fallback for missing features: everything on the [advanced SQL](query-advanced.md) page is typed and validated, so reach for `Raw` only past that edge.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/query](https://pkg.go.dev/liteorm.org/query).

## Raw[T]

`query.Raw[T]` runs a statement and maps each row into a struct `T` — usually a small struct shaped to the projection, with `db:"..."` tags where the column names differ from the fields:

```go
type catStat struct {
	Category string `db:"category"`
	Items    int64  `db:"items"`
	Total    int64  `db:"total"`
}

stats, err := query.Raw[catStat](ctx, db,
	`SELECT category, count(*) AS items, sum(stock) AS total
	 FROM products GROUP BY category ORDER BY total DESC`)
```

`Raw` sends your SQL to the database untouched, so write the target dialect's placeholders: `?` on SQLite and MySQL, `$1, $2, …` on Postgres, `@p1, @p2, …` on SQL Server. Args bind positionally to those placeholders — pass values as arguments, never interpolate them into the string:

```go
// Postgres: $n placeholders, passed through as written.
cheap, err := query.Raw[Product](ctx, db,
	`SELECT * FROM products WHERE price < $1 ORDER BY price`, 40)
```

### One statement for every backend

`query.RawWithMarkers[T]` is `Raw` for SQL whose parameters are `?` markers on every backend, as in a builder fragment. LiteORM renders them as the dialect's placeholders, so one text runs everywhere its SQL does. `query.ExecWithMarkers` is the same for a statement that returns no rows, with the result of the session's `Exec`:

```go
cheap, err := query.RawWithMarkers[Product](ctx, db,
	`SELECT * FROM products WHERE price < ? ORDER BY price`, 40)

res, err := query.ExecWithMarkers(ctx, db,
	`UPDATE products SET stock = stock - ? WHERE id = ?`, 1, id)
```

| Use | When |
| --- | --- |
| `query.RawWithMarkers`, `query.ExecWithMarkers` | the statement runs on more than one backend, or you would rather not number placeholders |
| `query.Raw`, the session's `Exec` | the statement is written for one backend, comes from a tool that already numbered its placeholders, or uses one parameter twice (`$1 … $1`) |

The [rules for question marks](#question-marks-in-a-fragment) are those of a fragment. A statement whose markers are not as many as its arguments is an error, and isn't sent. Rows are read the same way by both, as the next sections describe.

### A single column

When `T` is not a struct of columns, `Raw[T]` or `RawWithMarkers[T]` reads a one-column result straight into it: a number, a string, a `bool`, a `time.Time`, a pointer to one of them, or a type that implements `sql.Scanner`, such as `sql.NullString` (on Postgres also a `netip.Addr`, `netip.Prefix` or `net.IPNet`):

```go
counts, err := query.Raw[int64](ctx, db, `SELECT count(*) FROM products`)
names, err := query.Raw[sql.NullString](ctx, db, `SELECT nickname FROM users ORDER BY id`)
```

A result of several columns is an error naming their number, and so is a `NULL` a `T` can't hold; read a nullable column into a pointer or a `sql.Null` type. [`WithNullAsZero`](../reference/configuration.md#withnullaszero), which is about struct fields, doesn't change that. Inside a typed query, [`Pluck` and `PluckRaw`](query-streaming.md#pluck-a-single-column) read one column the same way.

### Strict scanning

`Raw` fills a struct by column name. By default it ignores what doesn't match: a result column no field maps to is discarded, and a field with no result column keeps its zero value. That suits reading a few columns into a full model, but a typo in an alias then looks like real data. Open the database with `liteorm.WithStrictScan(true)` to make both an error:

```go
db, err := postgres.Open(ctx, dsn, liteorm.WithStrictScan(true))

_, err = query.Raw[catStat](ctx, db, `SELECT category, count(*) AS itmes FROM products GROUP BY category`)
// liteorm: strict scan into main.catStat: no readable field for result column "itmes"; no result column for field Items ("items"), Total ("total")
```

The setting applies to the whole database, its transactions and pinned connections included, and to every read of whole rows:

| Read | A result column without a field | A field without a result column |
| --- | --- | --- |
| `Raw` into a struct, `Into` | error | error |
| `All`, `First`, `Iter`, `Returning`, the `orm` reads and eager loads | error | error |
| `All`, `First`, `Iter` after `Project` | error | allowed: the projection leaves fields out on purpose |
| `Raw` of a single column, `Pluck`, `PluckRaw`, aggregates | nothing to match | nothing to match |

The queries LiteORM builds select exactly the columns their model reads, so strict scanning changes nothing for them. A field reads don't fill (`writeonly`), an association and a skipped field need no column, and a result column of a `writeonly` field counts as one without a field. The check runs whether or not the result has rows. To read part of a model with `Raw` in strict mode, declare a struct of the columns you select.

## One row by hand: QueryRow

For a statement whose columns you scan yourself, `*liteorm.DB`, `*liteorm.Tx` and the `liteorm.Transactor` that stands for either have `QueryRow`, which works like `QueryRowContext` in `database/sql`. It takes the SQL verbatim, as `Raw` does, and puts every error off until `Scan`:

```go
var name string
var stock int64
err := db.QueryRow(ctx, `SELECT name, stock FROM products WHERE id = $1`, id).Scan(&name, &stock)
if errors.Is(err, liteorm.ErrNoRows) {
	// no such product
}
```

`Scan` reads the first row, closes the result and returns `liteorm.ErrNoRows` when there is none. Always call it: until then the row holds its connection. `Err` reports a failure to run the query without scanning. A `*sql.RawBytes` destination is an error, since the row is closed before you could read it. For several rows, use `Query` and close the `Rows` it returns.

## Raw fragments inside a typed query

You rarely need a fully raw statement. A raw fragment sits inside a builder query and takes `?` markers on every backend. Most one-off SQL fits *inside* a typed builder as a fragment, so you keep the typed predicates, ordering, and scanning around it:

- `Where("frag", args...)` adds a raw, `AND`-joined predicate — for a condition that spans joined tables or uses SQL the typed predicates don't cover.
- `RawOrderTerm("...")` and `RawExpr("...", args...)` are raw terms for `OrderBy` and `GroupBy` (a collation, a function). `GroupBy` takes a column among the `args`, as in `RawExpr("lower(?)", name)`, but no bound value.
- `Project("...")` overrides the SELECT list; `RawExpr("...", args...)` is the raw item inside an [`Into`](query-streaming.md) or [`ProjectExprs`](query-advanced.md#a-typed-select-list-for-a-subquery) list.
- `Having("frag", args...)` and a raw `Join("clause", args...)` cover the remaining clauses.

```go
restock, err := query.Select[Product](db).
	Filter(query.Col[bool]("active").Eq(true)).        // typed
	Where("stock > ?", minStock).                      // raw fragment
	OrderBy(query.RawOrderTerm("length(name) DESC")).     // raw ordering
	All(ctx)
```

A raw fragment is **not** column-validated — a typo in a `Where` string fails at the database, not at build time, unlike a typed `Filter` predicate. Keep as much of the query typed as you can, and reserve raw fragments for the piece that genuinely needs them.

### A raw condition as a predicate

`Where` adds its condition to one statement. `query.RawPredicate("…", args...)` takes the same SQL and gives a predicate, which goes wherever a typed one does: into `query.Or`, `And` and `Not`, and into the `Filter` of a select, an update, a delete and a repository. Write only the part in SQL that the typed operators can't say, and use the value as often as you need it:

```go
inSession := query.And(
	query.Col[string]("kind").In("code", "refresh"),                                 // typed, checked
	query.RawPredicate("data ->> 'sub' = ? AND data ->> 'sid' = ?", userID, session), // SQL
)
grants, err := query.Select[Session](tx).Filter(inSession).All(ctx)
if err != nil {
	return err
}
_, err = query.Update[Session](tx).Set(query.Col[bool]("active").To(false)).Filter(inSession).Exec(ctx)
```

The condition is always put in parentheses, so an `OR` in it can't reach past them. Unlike in `Where`, a number of `?` other than that of the arguments is an error before the statement is sent, and so is a blank text. The rules for [question marks](#question-marks-in-a-fragment) and [lists](#a-list-after-in) are those of every fragment.

A column token among the arguments of a `RawPredicate` or a `Where`, of a `Having` or of the condition of a join, is written into the SQL as its name, instead of being bound as a value. It is checked against the model and quoted, and next to a join it is qualified with the query's own table. Another table's column says so with `.Of("orders")`, and is `.Unvalidated()` too when the model has none of that name:

```go
at := query.Col[time.Time]("created_at")
stale, err := query.Select[Session](db).
	Filter(query.RawPredicate("? < now() - ?::interval", at, 24*time.Hour)). // Postgres: by the server's clock
	All(ctx)
```

This holds for selects, updates, deletes, `Repo` views and the [`Filter` of an upsert](query-writing.md#update-the-row-only-on-a-condition), where `.Proposed()` names the row of the insert. Names in the text itself are sent as you write them. The other raw fragments, `PluckRaw`, the `From` of an update and `orm.LoadWhere`, take values only.

### Question marks in a fragment

Every `?` in a fragment stands for the next argument, except inside a string literal (`'really?'`), a quoted identifier (`"ok?"`, `` `ok?` ``, and `[ok?]` where the dialect quotes with brackets), or a comment, where it is part of the text. A Postgres dollar-quoted string (`$$ok?$$`) is a literal too, and what is a comment depends on the dialect: `#` starts one on MySQL, block comments nest on Postgres and SQL Server, and in an executable comment (`/*! … */` on MySQL and MariaDB, `/*M! … */` on MariaDB) a `?` is a marker, since the server runs that text. A quote inside a literal is part of it when it is doubled (`'it''s ?'`), the spelling every backend reads. On MySQL and MariaDB a backslash also escapes the character after it in a string literal, `'…'` or `"…"`, so `'it\'s ?'` is one literal holding a `?`, as the server reads it; under a `sql_mode` with `NO_BACKSLASH_ESCAPES` the backslash is an ordinary character there, and `mysql.Open` reads the session's mode to match (`dialect.FeatBackslashEscapes`). Set that mode in the server's configuration or with the DSN parameter `sql_mode`, so that every connection has it, not with `SET SESSION` after `Open`. A column whose name holds a `?` works in the typed API and in a fragment that quotes it. A fragment, or a whole built statement, that contains a NUL byte is an error.

Postgres's `jsonb` operators `?`, `?|` and `?&` are spelled with the marker character. Write the `?` of an operator twice:

```go
sel.Where("data ?? ?", "k")                 // data ? $1
sel.Where("data ??| ?", []string{"a", "b"}) // data ?| $1
sel.Where("data ??& ?", []string{"a", "b"}) // data ?& $1
```

`??` works in every fragment and in `RawWithMarkers` and `ExecWithMarkers`. In `query.Raw`, whose SQL is sent as written, the operator is a single `?`. The operators use a GIN index on the column, which the functions behind them (`jsonb_exists` and the like) don't. To test one key's value rather than its presence, the typed `query.JSON` predicates cover it (see [Postgres features](postgres.md#json-path-extraction-and-containment)).

### A list after IN

A slice or an array bound to the marker after `IN` or `NOT IN`, with or without parentheses, is written out as one parameter per element:

```go
sel.Where("status IN ?", []string{"open", "new"})    // status IN ($1, $2)
sel.Where("id NOT IN (?) AND kind = ?", ids, "book") // id NOT IN ($1, $2, $3) AND kind = $4
```

An empty list compares with nothing, as the typed `In()` and `NotIn()` do: `IN` matches no row and `NOT IN` every row, a NULL included; so does a row of columns, `(a, b) IN ?`, on the backends that have them (SQL Server doesn't). An `Update`, `Delete` or `DeleteMatching` whose only condition is a column, or such a row, `NOT IN` an empty list is refused like a WHERE-less one, also when a `RawPredicate` says it or `query.Not` makes it of an `IN`. So is one whose text joins several such tests, and nothing else, with `AND`, `OR` or `NOT`: `a NOT IN ? AND b NOT IN ?` with two empty lists. Comments make no difference. Beside a condition of another kind the text is taken as it is: `a NOT IN ? OR b = 1` writes every row when the list is empty. Write that one with `query.Or`, which is refused.

This happens in every fragment that takes arguments: `Where` of a query, an update, a delete and a `Repo`, `RawPredicate`, `Having`, the joins, `PluckRaw` and `PluckRawFirst`, `ToRaw`, `UpdateBuilder.From`, `orm.LoadWhere`, and in `RawWithMarkers` and `ExecWithMarkers`. `query.Raw` and the session's own `Query` and `Exec` send their arguments as they are.

Only a marker that is the whole right side of an `IN` takes a list. Anywhere else the slice is bound as one value, so on Postgres `id = ANY(?)` still binds an array. A `[]byte` and a type that implements `driver.Valuer` are values everywhere. An element that is a slice itself is a row of values, for the databases that compare rows: `(a, b) IN ?` with `[][]any{{1, "x"}, {2, "y"}}` is `(a, b) IN (($1, $2), ($3, $4))`.

Each element is a parameter, and a database limits how many a statement can have: about 2,100 on SQL Server, 32,766 on SQLite, 65,535 on Postgres, MySQL and MariaDB. The typed `In` has the same limit. A longer list is an error of the database: split it, or on Postgres bind it as one array with `= ANY(?)`.

## No query hints — use Raw

The builder deliberately has no API for engine-specific query hints (index hints, `FORCE INDEX`, optimizer directives, and the like). They're non-portable by nature, so rather than model them per dialect, LiteORM leaves them to `Raw` — write the full statement with the hint inline and scan it into your struct. The same goes for any other backend-specific syntax the typed API doesn't expose.

## See also

- [Advanced SQL](query-advanced.md) — CTEs, window functions, set ops, and locking, all typed (try these before `Raw`).
- [Streaming & aggregates](query-streaming.md) — `Pluck` / `PluckRaw` for single columns of a typed query.
- [Reading data](query-reading.md) — the typed predicates a raw `Where` composes with.
- [Errors](errors.md) — how a failing raw statement surfaces.
