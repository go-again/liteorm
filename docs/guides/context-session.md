# Context & session

Two small conventions run through the whole library and make it composable: every handle you pass to the front-ends is a `Session`, and every call that touches the database takes a `context.Context`. Because `*DB` and `*Tx` both satisfy `Session`, the same [query builder](query.md) and [orm](orm.md) code runs unchanged on a connection or inside a [transaction](transactions.md).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org).

## The Session concept

`liteorm.Session` is the handle the front-ends operate against. It is a small interface — a statement executor that also knows its dialect and logger:

```go
type Session interface {
	Querier // Query / Exec
	Dialect() dialect.Dialect
	Logger() *slog.Logger
}
```

Two concrete types satisfy it, and nothing else needs to:

- `*liteorm.DB` — the primary handle a backend's `Open` returns (e.g. `sqlite.Open`). It runs each statement directly on the connection or pool.
- `*liteorm.Tx` — a transaction, returned by `db.Begin(ctx)` or handed to your closure by `liteorm.Transaction`. It runs each statement inside that transaction, under the same logger and observers as the `DB` it came from. A transaction that other code began [becomes one too](transactions.md#one-transaction-with-other-code).

Both the [`query`](query.md) and [`orm`](orm.md) front-ends take a `Session`, never a concrete `*DB`:

```go
func Select[T any](sess liteorm.Session) *query.SelectBuilder[T]
func NewRepo[T any](sess liteorm.Session) *orm.Repo[T]
```

## Same code on a connection or a transaction

That one interface is why your data-access code doesn't fork on whether a transaction is in play. Write a function against `liteorm.Session` and it works identically either way — call it on the `*DB` for a standalone operation, or hand it the `*Tx` to fold it into a larger unit of work:

```go
func topSpenders(ctx context.Context, sess liteorm.Session, n int) ([]Customer, error) {
	return query.Select[Customer](sess).
		OrderBy(query.Desc(query.Col[float64]("lifetime_spend"))).
		Limit(n).
		All(ctx)
}

// on a connection:
top, _ := topSpenders(ctx, db, 10)

// inside a transaction — identical function, transactional handle:
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	top, err := topSpenders(ctx, tx, 10)
	if err != nil {
		return err
	}
	return rewardAll(ctx, tx, top) // more work on tx, all committed or rolled back together
})
```

A repository is just as portable — bind `orm.NewRepo[T]` to whichever session you have:

```go
func transfer(ctx context.Context, sess liteorm.Session, from, to *Account) error {
	accounts := orm.NewRepo[Account](sess)
	if err := accounts.Update(ctx, from); err != nil {
		return err
	}
	return accounts.Update(ctx, to)
}
```

Passing `db` runs each update on its own; passing a `*Tx` runs both in one transaction. The function body doesn't change.

A function that must have its writes in one transaction whatever it is passed takes a `liteorm.Transactor` instead. That is a `Session` with `Begin`, `BeginTx` and [`QueryRow`](query-raw.md#one-row-by-hand-queryrow), and both `*DB` and `*Tx` are one: the function runs statements on it directly and hands it to [`liteorm.Transaction`](transactions.md#a-transaction-inside-another), which begins a transaction on a `*DB` and a savepoint on a `*Tx`. See [transactions](transactions.md) for the transaction helpers, and [query or orm?](query-or-orm.md) for mixing both front-ends on one session.

## Context goes to every call

Every method that reaches the database takes a `context.Context` as its first argument — the query finishers (`All`, `First`, `Count`, `Exists`, `Iter`), every `Repo` method, `AutoMigrate`, the migration runner, `Begin`/`Commit`/`Rollback`. Pass the request's context (or a derived one) down; don't reach for `context.Background()` except at a true top level.

```go
users, err := query.Select[User](db).Where("active").All(ctx)
err = orm.NewRepo[Order](db).Create(ctx, &order)
tx, err := db.Begin(ctx)
```

The context you pass is threaded to the underlying driver's `QueryContext` / `ExecContext`, so it carries all the way to the database call.

## Sharing handles between goroutines

- **`*liteorm.DB` is safe for concurrent use.** Open one per database, share it across the program, and let its pool give each statement a connection. A repository made on it can be shared as well, and so can a view of it, such as `repo.Where(…)`. The methods of a query builder change the builder, so let one goroutine finish it; any number may then run it.
- **A `*liteorm.Tx` is for one goroutine at a time**, and so is everything made from it: a repository or builder on it, and a nested transaction. It is one connection, whose statements run in order. To work in parallel, give each goroutine its own transaction. The same goes for the handle `RunPinned` passes to its callback, which is also one connection.
- **An [`Iter`](query-streaming.md) sequence is ranged on one goroutine.** Hand the rows, not the sequence, to other goroutines.
- **`Close` is safe to call from any goroutine, more than once.** Call it when the work is done: whether it waits for a transaction or rows still open depends on the backend, see [closing](../reference/backends.md#closing).

```go
g, ctx := errgroup.WithContext(ctx)
for _, id := range accountIDs {
	g.Go(func() error {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error { // its own transaction
			return settle(ctx, tx, id)
		})
	})
}
err := g.Wait()
```

## Deadlines and cancellation

Because the context reaches the driver, a deadline or cancellation on it propagates to the running statement:

```go
ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
defer cancel()

rows, err := query.Select[Report](db).All(ctx) // aborts if it overruns 2s
```

When the context is canceled or its deadline passes, the in-flight query is canceled and the call returns the context's error (`context.Canceled` or `context.DeadlineExceeded`). The same holds inside a transaction: canceling the context aborts the current statement, and you then `Rollback` and send nothing more, because on SQLite the transaction is [already over](transactions.md#when-the-database-ends-the-transaction). A single write outside a transaction can be stored all the same when its context ends while it runs, because the server may have finished it before it heard of the end. Where that matters, put it in a transaction: when `liteorm.Transaction` returns the context's error, nothing is stored. Streaming reads check it between rows: once the context is done, an [`Iter`](query-streaming.md) sequence yields no further row, not even one the driver has already buffered, but the context's error as its last pair, so a canceled request doesn't keep pulling rows and the loop sees why it ended. A sequence whose rows were all read before that ends normally.

Give long-running or user-facing work a bounded context so a slow or abandoned query can't hold a connection indefinitely.

## See also

- [Transactions](transactions.md) — `Transaction` / `TransactionRetry` and the `*Tx` handle.
- [Query or ORM?](query-or-orm.md) — both front-ends share the one Session.
- [The query builder](query.md) and [the orm front-end](orm.md) — what you run on a session.
- [Concurrency & locking](concurrency.md) — retrying a transaction on cancellation-adjacent failures.
