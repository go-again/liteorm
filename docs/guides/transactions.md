# Transactions

A transaction in LiteORM is a `*liteorm.Tx` you get from `db.Begin(ctx)`. It satisfies the same `liteorm.Session` interface as `*liteorm.DB`, so every builder, repository, and helper in both front-ends works on it unchanged — you just pass the transaction where you'd otherwise pass the database.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org).

## Begin, commit, rollback

`db.Begin(ctx)` starts a transaction. Commit it with `.Commit(ctx)` to persist your work, or `.Rollback(ctx)` to discard it. A deferred rollback is the safe idiom — it's a no-op once you've committed.

`Rollback` ends the transaction even when its context is already canceled, so a deferred rollback is safe on a request whose deadline has passed, and its error can be ignored.

**A transaction ends with the context it began with.** When the context given to `Begin` ends, LiteORM rolls the transaction back by itself and gives its connection back to the pool, whatever contexts the statements and the `Commit` have, and also when nobody calls `Rollback`. So don't begin with a context that has a deadline for the `BEGIN` alone and commit with another. A statement that runs at that moment with a context of its own is stopped on Postgres; on the other backends the rollback waits for it. Afterward the rows of the transaction and its `Commit` return an error that matches the context's, `context.Canceled` or `context.DeadlineExceeded`, and nothing is stored. The other calls return that error or `sql.ErrTxDone`.

`Rollback` waits until the transaction has ended and may then return `sql.ErrTxDone`. Once it has returned, the connection is free for the next statement, also on a connection that `RunPinned` holds. The driver closes the connection when it has to stop a statement or leaves many rows unread, as with [the context of a single statement](#when-the-database-ends-the-transaction); what a `RunPinned` callback does after that fails. On SQLite, MySQL and SQL Server the context you pass to `Rollback` is not used. On Postgres the `ROLLBACK` runs on it: when it has ended, and the one of `Begin` hasn't, the connection is closed instead, which makes the server discard the transaction.

A `Commit` with a context that has ended also returns its error, on every backend, and nothing is stored. Once the `COMMIT` is on its way, the end of the context no longer stops it: the call waits for the server and returns its answer, so a deadline doesn't limit how long the `COMMIT` itself takes.

When the connection breaks while the `COMMIT` runs, the work may be stored or not: see [when a COMMIT gets no answer](#when-a-commit-gets-no-answer).

```go
tx, err := db.Begin(ctx)
if err != nil {
	return err
}
defer tx.Rollback(ctx) // harmless after a successful Commit

repo := query.NewRepo[Account](tx)
if err := repo.Insert(ctx, &from); err != nil {
	return err
}
if err := repo.Insert(ctx, &to); err != nil {
	return err
}

return tx.Commit(ctx)
```

Because the transaction is a `Session`, both front-ends run inside it the same way they run on the database:

```go
// query builder, inside the tx
hot, err := query.Select[Product](tx).
	Filter(query.Col[bool]("active").Eq(true)).
	All(ctx)

// orm repository, inside the tx
posts := orm.NewRepo[Post](tx)
err = posts.Create(ctx, &p)
```

## Transaction options

`db.BeginTx(ctx, opts)` begins a transaction with a `liteorm.TxOptions`. `IsoLevel` takes one of the typed constants `liteorm.IsoReadUncommitted`, `IsoReadCommitted`, `IsoRepeatableRead`, `IsoSerializable` or `IsoSnapshot`; leave it unset (`IsoDefault`, the zero value) for the backend's default level. Any other value is an error from `BeginTx`, so a misspelled level never silently runs at the default:

```go
tx, err := db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
```

A backend runs a standard level it doesn't implement at the next stricter one: Postgres runs read uncommitted as read committed, and a SQLite transaction is always serializable. `IsoSnapshot` is SQL Server's `SNAPSHOT` isolation: the transaction reads the data as committed when it began, and updating a row another transaction changed since then fails with `liteorm.ErrSerialization`. The database must allow it (`ALTER DATABASE … SET ALLOW_SNAPSHOT_ISOLATION ON`), or the transaction's first statement fails. The other backends have no such level, and `BeginTx` returns an error for it (the dialect's `FeatSnapshotIsolation` flag says which backends have it).

On SQL Server a [`SkipLocked`](concurrency.md#row-locks-on-sql-server) read that locks for update works up to `IsoRepeatableRead`; at `IsoSerializable` and `IsoSnapshot` the server refuses it and ends the transaction. Leave a queue worker's level unset.

A level lasts as long as its transaction: when the transaction commits, rolls back or fails to begin, its connection is back at the backend's default level before anything else uses it. SQL Server keeps a level on the session, so LiteORM sets `READ COMMITTED` again there, with one extra statement after each transaction that asked for a level. A level you set yourself with `SET TRANSACTION ISOLATION LEVEL` is yours to reset.

`ReadOnly` begins a transaction that refuses writes on Postgres, MySQL and a local SQLite database; a write inside it fails with `liteorm.ErrReadOnly` (see [Errors](errors.md)). On SQLite the transaction makes its connection query-only (`PRAGMA query_only`) and makes it writable again when it commits, rolls back or its context ends, so a pooled connection never stays read-only. That goes for a `*sql.DB` that you give to `sqlite.WrapDB` too, if its driver has the database in this process. A remote [quicSQL](quicsql.md) session can't make a transaction refuse writes, so `BeginTx` returns an error for `ReadOnly` there; restrict writes with the server's grants instead. SQL Server has no read-only transactions, so `BeginTx` refuses `ReadOnly` there with an error matching `liteorm.ErrUnsupported`; a write to a SQL Server database set `READ_ONLY` fails with `ErrReadOnly`. `Deferrable` is Postgres-only: with `IsoSerializable` and `ReadOnly` it waits for a snapshot that can't fail with a serialization error, which suits long reports. The other backends return an error from `BeginTx` when `Deferrable` is set.

```go
report, err := db.BeginTx(ctx, liteorm.TxOptions{
	IsoLevel:   liteorm.IsoSerializable,
	ReadOnly:   true,
	Deferrable: true, // Postgres only
})
```

## When the database ends the transaction

Some errors end the whole transaction in the database, and not just the statement:

- on SQLite, an `INSERT`, `UPDATE` or `DELETE` whose context is canceled or passes its deadline while it runs, and a conflict in an `INSERT OR ROLLBACK`;
- on MySQL, a deadlock, and any statement that commits by itself, such as a `CREATE TABLE`;
- on SQL Server, an error under `SET XACT_ABORT ON`, a deadlock, some conversion errors, and an upsert or an `InsertFrom` that would update the same row twice;
- on every server, the end of the connection. On Postgres, MySQL and MariaDB the driver closes it when the context of a statement ends while the statement runs.

On SQL Server, and on a closed connection, what follows such an error is refused. On SQLite and MySQL a later statement on the same handle would run outside any transaction: it is stored at once, and rolling back doesn't undo it. So return the error of a failed statement from the transaction, and don't go on after one, above all when you gave that statement a shorter deadline than the rest.

When the statement ran in a [nested transaction](#nested-transactions-are-savepoints), LiteORM notices that there is no savepoint left to go back to, or no connection. A nested transaction that can't begin for that reason notices it too. The nested transaction's error then matches `liteorm.ErrTransactionLost`, and so does that of every later statement on the enclosing transaction and of its `Commit`, which send nothing to the database. The error names the one that ended the transaction, so `liteorm.IsRetryable` is still true after a deadlock, and `errors.Is(err, context.DeadlineExceeded)` after a deadline. Without nesting nothing tells LiteORM, so a statement that may be cut short and that you want to go on after belongs in a nested transaction.

A remote [quicSQL](quicsql.md) session differs in both respects. A statement that got no answer, because its context ended while it ran or the connection failed, ends the transaction there also when it was a read, and nesting doesn't help. LiteORM notices without a nested transaction: at the next use of the transaction it asks the server whether it is still there, and that use, every later statement and `Commit` then fail with `liteorm.ErrTransactionLost`. Nothing of the transaction is stored.

A change of the schema on MySQL and MariaDB is the case that comes without an error. `CREATE`, `ALTER` and `DROP` commit whatever the transaction did before them, and what follows is stored statement by statement, so an error returned from `liteorm.Transaction` afterward undoes nothing. A transaction nested in it after that fails with `liteorm.ErrTransactionLost` (the server's error 1305, a savepoint that does not exist), although its own statements are stored. So change the schema, by hand or with `AutoMigrate`, before the transaction and not in it. SQLite, Postgres and SQL Server roll a change of the schema back with the rest.

## When a COMMIT gets no answer

When the connection breaks after the `COMMIT` was sent and before the database answered, nobody can tell whether the work is stored: all of it is, or nothing. `Commit`, `liteorm.Transaction` and its siblings then return an error that matches `liteorm.ErrUnknownResult` and wraps the driver's, such as `unexpected EOF` or `invalid connection`. LiteORM doesn't repeat anything by itself: `liteorm.IsRetryable` is false, and `TransactionRetry` doesn't run its function again, since the work might be done twice. A program that must know stores a row with an id of its own in the transaction, and looks for it afterward:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if err := orm.NewRepo[Payment](tx).Create(ctx, &p); err != nil { // the program made p.ID
		return err
	}
	return book(ctx, tx, p)
})
if errors.Is(err, liteorm.ErrUnknownResult) {
	_, err = orm.NewRepo[Payment](db).Get(ctx, p.ID) // no error: it is stored
}
```

The server may still be at work on the `COMMIT` then, so look again after a moment before you take a missing row for the answer.

Any other error of the `COMMIT` is the database's answer, and nothing is stored. A SQLite database in the same process always answers; a remote [quicSQL](quicsql.md) server may not. A single write outside a transaction can lose its answer in the same way, and returns only the driver's error.

## The closure helper

`liteorm.Transaction` runs a function in a transaction and handles the commit, rollback, and panic-rollback for you — the manual dance above, done correctly once. It commits when the function returns nil, rolls back when it returns an error (returning that error), and rolls back and re-raises if the function panics. A function that exits its goroutine instead of returning (`runtime.Goexit`, which `t.FailNow` and `t.Fatal` call in a test) also rolls the transaction back, so the connection is never left holding an open transaction.

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if err := orm.NewRepo[Account](tx).Update(ctx, &from); err != nil {
		return err // rolls back
	}
	return orm.NewRepo[Account](tx).Update(ctx, &to)
})
```

The helper ends the transaction, so the function must not. Calling `Commit` or `Rollback` on the `tx` it was given returns `liteorm.ErrManagedTransaction`, and the transaction is then rolled back whatever the function returns: `Transaction` never reports success for work the function meant to end early. To roll back, return an error. A nested transaction the function opens with `tx.Begin` is its own to commit or roll back.

[Options](#transaction-options) go last, on `Transaction` and on each of the forms below:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	return transfer(ctx, tx, from, to, amount)
}, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
```

The second argument is a `liteorm.Transactor`, a `Session` that can begin a transaction, which is a `*DB` or a `*Tx`; on a transaction the function runs in a [savepoint](#a-transaction-inside-another).

### Returning a value

`liteorm.TransactionValue` is the same helper for a function that returns a value beside its error, so a result needs no variable outside the closure:

```go
order, err := liteorm.TransactionValue(ctx, db, func(tx *liteorm.Tx) (Order, error) {
	o := Order{CustomerID: customerID}
	if err := orm.NewRepo[Order](tx).Create(ctx, &o); err != nil {
		return o, err // rolls back; order is the zero Order
	}
	return o, reserveStock(ctx, tx, o)
})
```

You get the value only once the transaction has committed. When the function or the commit fails, the result is the zero value of its type, whatever the function returned: the row it describes, its generated key included, was rolled back.

### Retrying on contention

Under `serializable` (or `repeatable read`) isolation, a transaction can fail with a serialization or deadlock error that is safe to retry, and under any isolation a statement can give up waiting for a lock — the database is telling you to run the whole unit of work again. `liteorm.TransactionRetry` does exactly that, re-running the function on a fresh transaction while the error is a retryable one ([`liteorm.IsRetryable`](errors.md) — a deadlock, a serialization failure or a lock timeout, normalized identically across every backend), and returning any other error (or success) immediately:

```go
err := liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{
	MaxAttempts: 5,
	Backoff:     func(attempt int) time.Duration { return time.Duration(attempt) * 10 * time.Millisecond },
}, func(tx *liteorm.Tx) error {
	return transfer(ctx, tx, from, to, amount)
})
```

`RetryPolicy.MaxAttempts` is the maximum number of attempts (a value of 0 or less means a single attempt), and the last error is returned once they are exhausted. `Backoff` gets the 1-based number of the attempt that just failed and returns how long to wait before the next; a `nil` `Backoff` retries immediately, and a context that ends between attempts stops the retries. The error then matches both the context's error and the last attempt's, so `errors.Is(err, context.DeadlineExceeded)` and `liteorm.IsRetryable(err)` are both true: check the context first in a retry loop of your own.

`liteorm.TransactionRetryValue` retries a function that returns a value, and returns the value of the attempt that committed.

Each attempt is a new transaction, so the function must be safe to run more than once: read your inputs and compute inside the closure rather than closing over state a previous attempt changed.

Test for contention with `IsRetryable` rather than one sentinel, because which one you get depends on the backend: a contended SQLite write is a lock timeout (`ErrLockTimeout`, once the `busy_timeout` runs out), since read-write transactions take the write lock when they begin, and a serialization failure only on a database opened with the deferred transaction lock, when a transaction that started by reading tries to write after another connection committed (see [SQLite's single-writer model](concurrency.md#sqlites-single-writer-model)); Postgres and MariaDB report a serialization failure where MySQL and SQL Server report a deadlock or a lock timeout. `TransactionRetry` begins each attempt with the options you pass it, such as `liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}`; a transaction you begin yourself with `db.BeginTx` is retried with the same `IsRetryable` test in a loop of your own. To retry an [optimistic-locking](concurrency.md#optimistic-locking-with-a-version-column) conflict too, return a retryable error such as `liteorm.ErrSerialization` from the closure on a stale write.

## Nested transactions are savepoints

Calling `.Begin(ctx)` on a transaction opens a nested transaction implemented as a SAVEPOINT, and nesting can go as deep as you like. The nested handle is a `*liteorm.Tx` like the outer one:

- `Commit` on the nested handle releases the savepoint (`RELEASE SAVEPOINT`; a no-op on SQL Server, which has no release). Its work stays pending in the outer transaction and is persisted only when the outer transaction commits.
- `Rollback` on the nested handle rolls back to the savepoint and releases it, undoing only the work done since that savepoint; the outer transaction keeps everything before it and stays usable. Rows of a query that are still open, as when the function returns an error in the middle of a loop, are closed first, except on SQLite, which can roll back among them; what is left to read of them is then an error. `Commit` closes nothing: it is an error while rows are open, on every backend but SQLite.

Savepoints form a stack, and strict nesting (begin, finish, begin the next) is the usual shape. If you hold two at once, opened from the same handle or one inside the other, ending the older one ends the newer one too, as SQL defines it: rolling back the older undoes the work of both, and committing it keeps the work of both. A savepoint handle that has ended, by its own `Commit` or `Rollback` or with an older one, returns an error matching `sql.ErrTxDone` from every method and sends nothing to the database, so a late statement never runs in the enclosing transaction by mistake, and `defer sp.Rollback(ctx)` is as harmless after a `Commit` as it is on a transaction.

This lets you make part of a unit of work optional without abandoning the whole thing. On Postgres it is also the only way to go on after a failed statement, since any error aborts the enclosing transaction or savepoint until it is rolled back; see [after a failed statement](../reference/backends.md#transactions). A nested `Commit` or `Rollback` whose context has already ended returns the context's error and leaves the savepoint open, except for the `Commit` on SQL Server, which has nothing to send: roll it back with another context, or roll back the outer transaction. On Postgres a nested `Commit` after a failed statement is an error too, and the savepoint can still be rolled back. `liteorm.Transaction` does this rollback for you, so an error it returns for a nested transaction always means that nothing of it is left in the outer one.

```go
tx, err := db.Begin(ctx)
if err != nil {
	return err
}

query.NewRepo[Product](tx).Insert(ctx, &Product{Name: "Keeper"})

sp, err := tx.Begin(ctx) // nested = savepoint
if err != nil {
	return err
}
query.NewRepo[Product](sp).Insert(ctx, &Product{Name: "Doomed"})
sp.Rollback(ctx) // undo just the savepoint — "Keeper" survives

tx.Commit(ctx)
```

After this runs, `Keeper` is persisted and `Doomed` is not.

### A transaction inside another

`Transaction` and `TransactionValue` take a transaction as well as a database, so a function that needs its work to be atomic can ask for a transaction whether or not its caller has one open. Take a `liteorm.Transactor` and pass it on:

```go
func Register(ctx context.Context, db liteorm.Transactor, u *User) error {
	return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		if err := orm.NewRepo[User](tx).Create(ctx, u); err != nil {
			return err
		}
		return orm.NewRepo[Profile](tx).Create(ctx, &Profile{UserID: u.ID})
	})
}
```

Called with a `*DB`, `Register` commits its own transaction. Called with a `*Tx`, it runs in a savepoint: an error undoes what it did and leaves the caller's transaction as it was, and what it stored is committed with that one.

A `Transactor` is also a `Session`, so such a function runs its other statements on the same handle and passes it to functions that take a `Session`:

```go
func ChangeEmail(ctx context.Context, db liteorm.Transactor, id int64, email string) error {
	u, err := orm.NewRepo[User](db).Get(ctx, id) // on db itself
	if err != nil || u.Email == email {
		return err
	}
	return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		u.Email = email
		if err := orm.NewRepo[User](tx).Update(ctx, &u); err != nil {
			return err
		}
		return orm.NewRepo[EmailChange](tx).Create(ctx, &EmailChange{UserID: id, Email: email})
	})
}
```

The rollback of a savepoint runs even when the context has ended. If it fails, the error says so, and the caller should roll back too; when it fails because the database has [ended the whole transaction](#when-the-database-ends-the-transaction), the caller's transaction takes no more statements.

A savepoint has the isolation level and the access mode of its transaction, so a `TxOptions` with anything set is an error that matches `liteorm.ErrUnsupported`, from `tx.BeginTx` as well.

`TransactionRetry` on a transaction runs its function once and returns the error. A deadlock or a serialization failure concerns the whole transaction, and on some backends it has already ended it (MySQL rolls all of it back), so only the outermost `TransactionRetry` can run the work again. Return a retryable error from the outer function rather than going on after it.

### Carrying on after an error

A statement that fails on purpose, such as an insert that may hit a unique key, belongs in a transaction of its own. The function can then go on, on every backend, and its caller can pass it a transaction:

```go
func Claim(ctx context.Context, db liteorm.Transactor, name string, id int64) (int64, error) {
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		return orm.NewRepo[Handle](tx).Create(ctx, &Handle{Name: name, OwnerID: id})
	})
	if !errors.Is(err, liteorm.ErrUnique) {
		return id, err
	}
	taken, err := orm.NewRepo[Handle](db).Filter(query.Col[string]("name").Eq(name)).First(ctx)
	return taken.OwnerID, err
}
```

A function that rolls back its whole transaction instead and carries on outside it works only when nothing around it has begun one. For this insert there is also [`CreateIfAbsent`](crud.md#save-upsert-and-find-or-create), which stores the row or says that it was there.

## One transaction with other code

A job queue, code generated by sqlc or a package that is still on another ORM can work in the same transaction as LiteORM, so that all of it is stored or none. Whoever begins the transaction ends it.

**Other code in LiteORM's transaction.** `postgres.Tx(tx)` returns the `pgx.Tx` behind a `*Tx`; `mysql.SQLTx(tx)`, `mssql.SQLTx(tx)` and `sqlite.SQLTx(tx)` return the `*sql.Tx`:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if err := orm.NewRepo[Order](tx).Create(ctx, &order); err != nil {
		return err
	}
	pgxTx, ok := postgres.Tx(tx)
	if !ok {
		return errors.New("orders are kept in Postgres")
	}
	_, err := jobs.InsertTx(ctx, pgxTx, SendReceipt{OrderID: order.ID}, nil)
	return err
})
```

The second result is false for a `*DB` and for a session of another backend. The code that is lent the transaction must not commit it or roll it back. If it does, `Transaction` returns an error that matches `sql.ErrTxDone`, whatever became of the work. The transaction ends with the context of its `Begin` for the other code too. On Postgres LiteORM can't see what that code does with the `*pgx.Conn` it gets from the transaction's `Conn`, or through `LargeObjects`; once it has called one of them, the end of the context closes the network connection under it, and the pool gets the connection's place back when the transaction is committed or rolled back.

**LiteORM in a transaction that other code began.** `WrapTx` of the backend's package takes the `*liteorm.DB` and the driver's transaction, a `pgx.Tx` on Postgres and a `*sql.Tx` elsewhere, and returns a `*liteorm.Tx`. Its statements run with the logger, observers and scan settings of that `*DB`:

```go
pool, _ := postgres.Pool(db)
pgxTx, err := pool.Begin(ctx)
if err != nil {
	return err
}
defer pgxTx.Rollback(ctx)

if err := queries.WithTx(pgxTx).ReserveStock(ctx, item); err != nil { // sqlc
	return err
}
tx, err := postgres.WrapTx(db, pgxTx)
if err != nil {
	return err
}
if err := orm.NewRepo[Order](tx).Create(ctx, &order); err != nil {
	return err
}
return pgxTx.Commit(ctx)
```

- Begin the transaction on LiteORM's own pool, as here ([reaching the driver](connecting.md#reaching-the-driver)): its connections have the settings LiteORM relies on.
- `Commit` and `Rollback` on the result do nothing but return an error that matches `liteorm.ErrManagedTransaction`.
- `liteorm.Transaction` on it runs in a savepoint, so what the function did can fail and be undone while the other code goes on.
- Once the other code has ended the transaction, a statement on the result fails with an error that matches `sql.ErrTxDone`.
- What the end of a context does to the transaction is up to whoever began it. pgx, unlike `database/sql`, leaves it open.
- A transaction is for one goroutine at a time, whichever side uses it. Close the rows of one side before the other runs a statement.
- Savepoints that the other code opens nest with LiteORM's as long as each side finishes its own before it returns.

The runnable [`examples/withgorm`](../../examples/withgorm/) shares GORM's transactions this way, on SQLite and on Postgres.

## query and orm interoperate on one transaction

The two front-ends share LiteORM's core, so a value written through one is immediately visible to the other on the same transaction — no flush, no second connection, no surprises. Write declaratively with `orm` and read with the explicit `query` builder (or the reverse) inside a single atomic unit:

```go
tx, err := db.Begin(ctx)
if err != nil {
	return err
}
defer tx.Rollback(ctx)

// Write via the orm repository.
hopper := Author{Name: "Hopper", Email: "hopper@x.io"}
if err := orm.NewRepo[Author](tx).Create(ctx, &hopper); err != nil {
	return err
}

// Read it back via the query builder, on the same tx, before commit.
back, err := query.Select[Author](tx).
	Filter(query.Col[int64]("id").Eq(hopper.ID)).
	First(ctx)
if err != nil {
	return err
}
fmt.Println(back.Name) // "Hopper"

return tx.Commit(ctx)
```

## Errors during a transaction

The normalized error values work the same inside a transaction as outside it — check them with `errors.Is` and decide whether to roll back:

```go
if err := repo.Insert(ctx, &dup); err != nil {
	if errors.Is(err, liteorm.ErrUnique) {
		// handle the conflict; the deferred Rollback will discard the tx
		return err
	}
	return err
}
```

[Errors](errors.md#the-sentinels) lists the sentinels and what each backend maps to them; to decide whether to retry, test `liteorm.IsRetryable(err)` or let [`TransactionRetry`](#retrying-on-contention) do it.

## Where to next

- [The query front-end](query.md) — the builder and repository you run inside a tx.
- [The orm front-end](orm.md) — declarative models, equally transaction-aware.
- [Hooks](hooks.md) — lifecycle callbacks fire inside the transaction that triggered them.
