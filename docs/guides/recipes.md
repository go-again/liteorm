# Recipes

Copy-paste solutions to the tasks that come up most. Each links to the guide that explains it in depth. Assume `ctx` and an opened `db` are in scope.

## Paginate

Keyset ("cursor") pagination — stable and offset-free, the right choice for APIs:

```go
id := query.Col[int64]("id")
page, _ := query.Select[User](db).
	Filter(id.Gt(cursor)).   // cursor = last id seen (0 for the first page)
	OrderBy(query.Asc(id)).
	Limit(pageSize).All(ctx)
// next cursor = page[len(page)-1].ID
```

Classic offset pagination (rendered as `OFFSET…FETCH` on SQL Server):

```go
page, _ := query.Select[User](db).OrderBy(query.Asc(id)).Limit(pageSize).Offset(n).All(ctx)
```

## Insert many rows

```go
// orm: hooks and auto timestamps per row, keys read back where the dialect has RETURNING.
users := []*User{{Name: "a"}, {Name: "b"}, {Name: "c"}}
_ = orm.NewRepo[User](db).CreateInBatches(ctx, users, 500)

// query: no hooks, no keys read back; Postgres COPY on a *DB.
rows := []User{{Name: "d"}, {Name: "e"}}
_ = query.NewRepo[User](db).InsertMany(ctx, rows)
```

See [bulk insert](query-writing.md#bulk-insert) and [batches](crud.md#batches-createinbatches-and-findinbatches).

## Upsert (insert or update on conflict)

```go
_ = orm.NewRepo[Language](db).Upsert(ctx, &Language{Code: "en", Name: "English"},
	query.OnConflict("code").DoUpdate("name")) // only the name changes on a conflict

// ignore a conflicting row instead of updating it — portable INSERT OR IGNORE:
_ = orm.NewRepo[Visit](db).Upsert(ctx, &Visit{URL: u}, query.OnConflict("url").DoNothing())

// the same, and know whether the row was new:
first, _ := orm.NewRepo[Visit](db).CreateIfAbsent(ctx, &Visit{URL: u}, "url")

// add to a counter: the stored value plus the one passed, for a batch in one statement
n := query.Col[int64]("n")
_ = query.NewRepo[Tally](db).UpsertMany(ctx, tallies, query.OnConflict("key").Set(n.ToExpr("? + ?", n, n.Proposed())))
```

Update the row only on a condition with [`Filter`](query-writing.md#update-the-row-only-on-a-condition).

## Claim an idempotency key

One caller gets the key, when nobody has it or whoever had it is older than a day. The others get the row of that caller, which stays locked until the transaction ends, so no cleanup can delete it before it is read:

```go
type Key struct {
	Key         string    `orm:"key,pk,size:100"`
	RequestHash string    `orm:"request_hash"`
	CreatedAt   time.Time `orm:"created_at,omitzero,default:now()"` // the server's clock
}

func claim(ctx context.Context, db *liteorm.DB, k Key) (winner Key, mine bool, err error) {
	at := query.Col[time.Time]("created_at")
	err = liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{Max: 5}, func(tx *liteorm.BoundTx) error {
		keys := orm.NewRepo[Key](tx)
		winner, mine = k, true
		err := keys.Upsert(ctx, &winner, query.OnConflict("key").
			DoUpdate("request_hash", "created_at"). // created_at must be here
			Filter(query.RawPredicate("? < now() - ?::interval", at, 24*time.Hour)))
		if errors.Is(err, liteorm.ErrNoRows) {
			mine = false
			winner, err = keys.Get(ctx, k.Key)
		}
		return err
	})
	return winner, mine && err == nil, err
}
```

- **`created_at` has to be among the updated columns.** Without it the row stays old, the next caller meets the condition too, and every one of them gets the key.
- **Use the `orm` repository, and leave `CreatedAt` zero.** Then the database stores its own `now()`, in a new row and in one that is taken over, and compares with the same clock, whatever the clocks of the servers in front of it say. The `query` repository stores the zero time as it is, the year 1: the row is old for good, and every caller gets the key.

The condition above is Postgres's. On SQLite it is `query.RawPredicate("? < datetime('now', '-1 day')", at)` and on SQL Server `query.RawPredicate("? < DATEADD(day, -1, CURRENT_TIMESTAMP)", at)`, with `default:(CURRENT_TIMESTAMP)` in the tag. When one clock in Go is good enough, set `CreatedAt` and use `Filter(at.Lt(k.CreatedAt.Add(-24*time.Hour)))`, the same on all three.

MySQL and MariaDB have no condition in an upsert. This works on every backend, with a statement for each step and the time that the caller has set in `CreatedAt`:

```go
func claimInSteps(ctx context.Context, db *liteorm.DB, k Key) (winner Key, mine bool, err error) {
	keys := query.NewRepo[Key](db)
	key, hash, at := query.Col[string]("key"), query.Col[string]("request_hash"), query.Col[time.Time]("created_at")
	for {
		if mine, err = keys.InsertIfAbsent(ctx, &k, "key"); err != nil || mine {
			return k, mine, err
		}
		n, err := query.Update[Key](db).Set(hash.To(k.RequestHash), at.To(k.CreatedAt)).
			Filter(key.Eq(k.Key), at.Lt(k.CreatedAt.Add(-24*time.Hour))).Exec(ctx)
		if err != nil || n == 1 {
			return k, n == 1, err
		}
		winner, err = keys.Get(ctx, k.Key)
		if !errors.Is(err, liteorm.ErrNoRows) {
			return winner, false, err
		}
		// Deleted since the insert met it: begin again.
	}
}
```

Keep the loop: an update of no row means that somebody else has the key, or that a cleanup has deleted the old row since `InsertIfAbsent` met it. Nothing holds the row between two statements outside a transaction. Inside one, `InsertIfAbsent` leaves the row it met locked on MySQL, MariaDB, SQL Server and SQLite, but not on Postgres.

## Fetch many rows by primary key

```go
users, _ := orm.NewRepo[User](db).GetByKeys(ctx, 1, 2, 3) // one WHERE id IN (...) query
```

## Process a large table without loading it all

Stream row-by-row with `Iter`, an `iter.Seq2` you range over:

```go
for u, err := range query.Select[User](db).Where("active = ?", true).Iter(ctx) {
	if err != nil { return err }
	// handle u
}
```

Or process in fixed-size chunks (keyset under the hood):

```go
err := orm.NewRepo[User](db).Where("active = ?", true).
	FindInBatches(ctx, 1000, func(batch []User) error {
		// handle batch
		return nil
	})
```

See [All, Iter or FindInBatches](query-streaming.md#all-iter-or-findinbatches).

## Atomically increment a column

Compute the new value in SQL — no read-modify-write race. `Inc`/`Dec` cover the common case; `ToExpr` handles any other expression:

```go
_, err := query.Update[Post](db).Set(query.Col[int64]("views").Inc(1)).Where("id = ?", id).Exec(ctx)
// arbitrary expression: .Set(query.Col[int64]("views").ToExpr("views * ?", 2))
```

## Eager-load only some related rows

Filter and order the batched children query (still one query, N+1-safe):

```go
orm.Load[Author, Post](ctx, db, authors, "Posts",
	orm.LoadWhere("published_at IS NOT NULL"),
	orm.LoadOrderBy("published_at DESC"))
```

## Pull a single column into a slice

```go
emails, _ := query.Pluck(ctx, query.Select[User](db).Filter(active), query.Col[string]("email")) // []string

// a raw scalar expression (aggregate, function, rowid):
maxViews, _ := query.PluckExprFirst[Post, int64](ctx, query.Select[Post](db), "MAX(views)")
```

## Prefix or substring search (wildcards escaped)

`HasPrefix`/`HasSuffix`/`Contains` escape the wildcards in the needle (`%`, `_`, and `[` on SQL Server), so user input matches literally instead of acting as wildcards:

```go
// id LIKE 'a1b2%' — a "100%" needle would not match everything
rows, _ := query.Select[Item](db).Filter(query.Col[string]("id").HasPrefix(idPrefix)).All(ctx)
```

## Project whether a related row exists

A boolean column saying whether a correlated subquery matches; see [subqueries: IN and EXISTS](query-joins.md#subqueries-in-and-exists):

```go
hasComment := query.ExistsSubquery("has_comment",
	query.Select[Comment](db).Filter(
		query.Col[int64]("post_id").EqCol(query.Col[int64]("id").Of("posts"))))

type row struct {
	ID         int64
	Title      string
	HasComment bool
}
rows, _ := query.Into[Post, row](ctx, query.Select[Post](db).OrderBy(query.Asc(query.Col[int64]("id"))),
	query.Name("id"), query.Name("title"), hasComment)
```

## Soft delete and restore

```go
posts := orm.NewRepo[Post](db)
posts.Delete(ctx, &p)              // soft delete (sets deleted_at); excluded from reads
posts.Restore(ctx, &p)             // un-delete: deleted_at back to NULL
posts.ForceDelete(ctx, &p)         // hard delete, even on a soft-delete model
gone, _ := posts.OnlyDeleted().Find(ctx) // the deleted rows
```

## Retry a transaction on a transient failure

`TransactionRetry` re-runs the closure on a fresh transaction while the error is a deadlock, a serialization failure or a lock timeout (`liteorm.IsRetryable`); see [retrying on contention](transactions.md#retrying-on-contention):

```go
err := liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{
	Max:     3,
	Backoff: func(attempt int) time.Duration { return time.Duration(attempt) * 50 * time.Millisecond },
}, func(tx *liteorm.BoundTx) error {
	return doWork(ctx, tx) // your repo/query calls on tx
})
```

## Map errors at an HTTP boundary

```go
switch {
case liteorm.IsNoRows(err):        return c.JSON(404, ...)
case liteorm.IsUniqueViolation(err): return c.JSON(409, ...) // duplicate
case liteorm.IsForeignKeyViolation(err): return c.JSON(409, ...)
case err != nil:                     return c.JSON(500, ...)
}
```

To say which value is taken, look at the constraint: [`liteorm.ViolationOf`](errors.md#finding-out-which-constraint).

## See also

- [Cheat sheet](../reference/cheatsheet.md) — the whole surface at a glance.
- Deep guides: [query](query.md) · [ORM](orm.md) · [associations](associations.md) · [soft delete](soft-delete.md) · [errors](errors.md) · [transactions](transactions.md).
