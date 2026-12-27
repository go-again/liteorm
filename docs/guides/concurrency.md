# Concurrency & locking

When two transactions touch the same rows at once, one of them has to yield. LiteORM gives you both ways to arbitrate that: pessimistic row locks that make a reader wait (or skip, or fail fast), and an optimistic version-column pattern that lets writers race and detects the loser. Whichever you pick, contention that the database reports as retryable is handled by [`liteorm.TransactionRetry`](transactions.md), and everything here builds on [transactions](transactions.md) and the normalized [errors](errors.md).

## Pessimistic locking

A locking read takes a lock on the rows it selects, held until the surrounding transaction commits or rolls back — so no one else can change them out from under you. In the `query` builder these are methods on the select, and they only mean something inside a transaction.

| I want… | Use |
| --- | --- |
| exclusive lock, block others until commit | `.ForUpdate()` |
| the same, but let others insert rows that refer to the locked ones | `.ForNoKeyUpdate()` |
| shared lock — others may read-lock, not write | `.ForShare()` |
| the same, but let others change the row, and only not delete it or change its key | `.ForKeyShare()` |
| lock available rows, skip ones already locked | `.SkipLocked()` |
| lock, but error immediately if any row is locked | `.NoWait()` |

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
	// Lock the account row for the duration of the transaction.
	acct, err := query.Select[Account](tx).
		Filter(query.Col[int64]("id").Eq(id)).
		ForUpdate().
		First(ctx)
	if err != nil {
		return err
	}
	// No other transaction can modify this row until we commit.
	if _, err := query.Update[Account](tx).
		Set(query.Col[int64]("balance").To(acct.Balance - amount)).
		Filter(query.Col[int64]("id").Eq(id)).
		Exec(ctx); err != nil {
		return err
	}
	return nil
})
```

`ForNoKeyUpdate` is for a parent row that you read and then change, but whose key stays as it is. On Postgres a `ForUpdate` of an account also holds up every insert of an order for that account, because the foreign key needs the account's row; `ForNoKeyUpdate` renders `FOR NO KEY UPDATE`, which lets those inserts through and still excludes other writers and lockers of the row. The other databases have no such lock, and there it is the same as `ForUpdate`: on MySQL and MariaDB the inserts wait, and on SQL Server neither lock holds them up.

`ForKeyShare` is the lock that a foreign key itself takes: it keeps the row there while you insert something that belongs to it. On Postgres it renders `FOR KEY SHARE`, and other transactions can still update the row's other columns, also after a `ForNoKeyUpdate`; they wait only to delete the row or to change its key. Elsewhere it is the same as `ForShare`, which holds up every change of the row.

`SkipLocked` and `NoWait` both imply a lock, defaulting to `FOR UPDATE` when you didn't call one of the other four first. `SkipLocked` makes the read quietly omit rows another transaction already holds — ideal for handing out work without contention. `NoWait` makes the read fail fast with `liteorm.ErrLockTimeout` instead of blocking, so a caller can back off rather than queue. A read has one wait policy: if you call both, the last call wins.

Postgres, MySQL, MariaDB and SQL Server lock rows (`FeatRowLocking`). MariaDB spells a shared lock `LOCK IN SHARE MODE`, and SQL Server takes locks as [table hints](#row-locks-on-sql-server); the builder renders what the server wants. On SQLite these methods raise a clear build error rather than silently doing nothing, unless you say that [the lock may be left out there](#code-that-also-runs-on-sqlite) — see the [single-writer note](#sqlites-single-writer-model) for why it has no need of them.

On a `UNION` compound the lock goes on the whole compound, never on a single arm. MySQL and SQL Server then lock the rows of every arm. Postgres allows no row lock on a compound (`FeatCompoundRowLock` is off there), so it is a build error: lock the rows in a separate `SELECT … FOR UPDATE` first, in the same transaction, or in a subquery each arm selects from:

```go
locked := func(alias, status string) *query.SelectBuilder[Job] {
	return query.FromSubquery[Job](tx, alias,
		query.Select[Job](tx).Filter(query.Col[string]("status").Eq(status)).ForUpdate())
}
jobs, err := locked("a", "pending").UnionAll(locked("b", "failed")).All(ctx)
```

### Locks with Exists and Count

`Exists` takes the lock too: it reads one matching row and locks it, so what it reports stays true until the transaction ends. When several rows match, it locks one of them, not all. When it returns false there is no row to lock, and nothing stops another transaction from inserting one; a unique constraint does.

```go
active, err := query.Select[Account](tx).
	Filter(query.Col[int64]("id").Eq(id), query.Col[bool]("active").Eq(true)).
	ForUpdate().
	Exists(ctx)
```

With `NoWait` it fails with `liteorm.ErrLockTimeout` when the row it reads is locked, and with `SkipLocked` it reports whether a matching row is free, and locks it.

`Count`, `Sum`, `Avg`, `Min`, `Max` and `CountCol` return an error on a query with a lock. Postgres refuses `FOR UPDATE` on an aggregate, so the builder refuses it on every backend instead of leaving the lock out. Lock the rows with a read and count what came back, `Pluck` of the key being the cheapest:

```go
ids, err := query.Pluck(ctx,
	query.Select[Job](tx).Filter(query.Col[string]("status").Eq("running")).ForUpdate(),
	query.Col[int64]("id"))
// len(ids) jobs, all held until the transaction ends
```

### Row locks on SQL Server

SQL Server has no `FOR UPDATE`. A lock is a hint on the table, held until the transaction ends like the clause elsewhere:

| Method | Renders |
| --- | --- |
| `ForUpdate()`, `ForNoKeyUpdate()` | `FROM [jobs] WITH (UPDLOCK, ROWLOCK)` |
| `ForShare()`, `ForKeyShare()` | `FROM [jobs] WITH (REPEATABLEREAD, ROWLOCK)` |
| `SkipLocked()` | adds `READPAST` |
| `NoWait()` | adds `NOWAIT` |

The code of a locking read is the same, with these differences in what it does:

- **A lock covers one table.** On a query with a join, or on one that selects from a `FromSubquery`, it is a build error. Lock each table's rows in a select of its own, in the same transaction, or set the lock on the subquery.
- **`ForShare` doesn't hold off `ForUpdate`.** Both keep other transactions from changing the row, and two `ForUpdate` reads exclude each other, but a row can be locked by one `ForShare` and one `ForUpdate` at a time. The holder of the update lock then waits when it writes. Use `ForUpdate` in every transaction that must take turns.
- **`SkipLocked` with an update lock needs `REPEATABLE READ` or lower.** In a transaction at the serializable or snapshot level the server refuses `READPAST` and ends the transaction. The default level, `READ COMMITTED`, is fine.
- **Rows the server reads can stay locked too.** With `Limit`, order by an indexed column, such as the primary key. For any other order the server reads and locks every matching row to sort them, and leaves nothing for the next worker.

### Code that also runs on SQLite

SQLite has no row locks, and a lock on a select is a build error there. To read a row and then write it in one transaction, it needs none: a read-write transaction of `sqlite.Open` holds the only write lock of the database from its start. A program for SQLite and a server says once, where it opens the database, that the lock may be left out:

```go
db, err := sqlite.Open(ctx, "app.db", liteorm.WithOptionalRowLocks(true))
```

`ForUpdate()` then runs as a plain read on SQLite and takes the lock on a server, and the code above works on both without asking which one it has. The option does nothing on a database that has row locks, so it can be passed to every `Open`.

It makes SQLite accept the lock, not have one. What differs:

- **`NoWait` doesn't fail at once.** The second transaction waits before it runs any query, where it begins, until the first one has ended. It fails with `liteorm.ErrLockTimeout` only after the busy timeout, five seconds by default. To fail sooner, open the database with a shorter one.
- **`SkipLocked` skips nothing.** Inside a read-write transaction no other one can hold a row, so a worker gets every matching row and no job runs twice. But the workers take turns: the second one can't begin while the first processes its batch, and gives up after the busy timeout. Keep the transaction short, or run one worker.
- **Outside a read-write transaction the query is a plain read.** On the `*DB` itself, or in a `ReadOnly` transaction, `SkipLocked` also returns the rows another transaction is working on, and `Exists` with `SkipLocked` says that such a row is free.
- **A transaction that begins without the write lock holds off nobody.** That is one of a database opened with the deferred transaction lock (`_txlock=deferred`), one on a remote session, and one that other code began. When another connection has written since its first read, its own write fails with a retryable error, so no change is overwritten, but the work has to run again.

What refuses a lock on every server refuses it with the option too: `Count` and the other aggregates, a single arm of a `Union`, and a scope of a write. Such code fails on SQLite as well, before it reaches a server.

Where only some queries may go without the lock, leave the option off and ask at those: `if tx.Dialect().Features().Has(dialect.FeatRowLocking) { q.ForUpdate() }`.

## A work queue with SkipLocked

`SkipLocked` is the canonical way to build a job queue on top of a table: many workers poll the same table, each grabs a batch of *unlocked* rows, and no two workers ever collide on the same job. Each worker runs one transaction per pull.

```go
type Job struct {
	ID     int64
	Status string `orm:"status"`
	Body   string
}

func pullBatch(ctx context.Context, db *liteorm.DB, n int) error {
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		// Claim up to n pending jobs, skipping any a sibling worker already holds.
		jobs, err := query.Select[Job](tx).
			Filter(query.Col[string]("status").Eq("pending")).
			OrderBy(query.Asc(query.Col[int64]("id"))).
			Limit(n).
			SkipLocked(). // implies FOR UPDATE
			All(ctx)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if err := process(ctx, j); err != nil {
				return err // whole batch rolls back; jobs stay pending
			}
			if _, err := query.Update[Job](tx).
				Set(query.Col[string]("status").To("done")).
				Filter(query.Col[int64]("id").Eq(j.ID)).
				Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}
```

Because the claimed rows stay locked until commit, a second worker running the same query at the same instant sees straight past them and claims the *next* unlocked batch — no double-processing, no explicit "claimed" flag, no lease table.

## Optimistic locking with a version column

Pessimistic locks are the wrong tool when contention is rare and holding a lock across think-time (a user editing a form, an HTTP round trip) would serialize everyone. The optimistic pattern instead lets writers proceed unblocked and detects a conflict at write time: carry an integer `version` column, and make every update assert the version it read and bump it in the same statement.

```go
type Document struct {
	ID      int64
	Body    string
	Version int64 `orm:"version"`
}
```

Read the row (no lock), do your work, then write conditionally on the version you saw. With a repository, put the version in a view: an update by key [keeps to the conditions of its view](scopes.md#writes-stay-in-the-view) and returns `ErrNoRows` when the row no longer matches.

```go
// saveDocument writes d, unless its row has changed since d was read.
func saveDocument(ctx context.Context, docs *orm.Repo[Document], d *Document) error {
	read := d.Version
	d.Version++
	err := docs.Where("version = ?", read).Update(ctx, d)
	if errors.Is(err, liteorm.ErrNoRows) {
		d.Version = read
		return errStaleWrite // changed or deleted since — reload and retry
	}
	return err
}
```

`Save`, `Delete` and `Updates` work the same way; for `Updates`, name the version among the columns: `Updates(ctx, d, "body", "version")`. Give new rows a version of 1 or 0 in the struct, and make every writer of the table count up: an update that leaves the column alone goes unnoticed.

Without the model at hand, the multi-row `query.Update` builder returns the rows-affected count, which is your conflict signal:

```go
doc, err := query.Select[Document](db).
	Filter(query.Col[int64]("id").Eq(id)).
	First(ctx)
if err != nil {
	return err
}

doc.Body = edited

version := query.Col[int64]("version")
n, err := query.Update[Document](db).
	Set(
		query.Col[string]("body").To(doc.Body),
		version.Inc(1), // version = version + 1, atomically
	).
	Filter(
		query.Col[int64]("id").Eq(doc.ID),
		version.Eq(doc.Version), // only if nobody else wrote
	).
	Exec(ctx)
if err != nil {
	return err
}
if n == 0 {
	return errStaleWrite // someone bumped the version first — reload and retry
}
```

When two clients read `version = 7` and both try to write, the database applies exactly one — that update matches and moves the row to `version = 8`; the other now matches zero rows (`n == 0`) and knows its copy is stale. No locks are held between the read and the write, so slow clients never block fast ones. The trade-off is that the losing client must reload and reapply its change, so this shines when conflicts are infrequent.

## Retrying on contention

Under `serializable` or `repeatable read` isolation the database may abort a transaction it can't order safely, or break a deadlock by killing one participant, and under any isolation a statement can give up waiting for a lock. All three are transient: LiteORM normalizes them to `liteorm.ErrSerialization`, `ErrDeadlock` and `ErrLockTimeout`, `liteorm.IsRetryable` is true for any of them on every backend, and `liteorm.TransactionRetry` re-runs the whole unit of work on a fresh transaction. Pair it with the optimistic pattern above by returning a retryable error on a stale write. See [retrying on contention](transactions.md#retrying-on-contention) for the policy, which error each backend reports, and how to retry at a non-default isolation level.

## SQLite's single-writer model

SQLite doesn't offer `FOR UPDATE` because it doesn't need it: a SQLite database has at most one writer at a time. A write transaction takes a database-wide write lock, so row-level locking would be redundant — the whole file is already serialized. This is why the locking methods raise a build error on the SQLite dialect rather than pretending to lock, unless the program [says that it relies on the write lock instead](#code-that-also-runs-on-sqlite).

The practical consequences: enable WAL mode so readers don't block the writer (and vice versa), and set a `busy_timeout` so a writer that finds the lock held waits briefly instead of failing instantly with `SQLITE_BUSY`. `sqlite.Open` does both, and begins every read-write transaction with `BEGIN IMMEDIATE`, which takes the write lock when the transaction starts. That is what lets the busy timeout cover a transaction that reads and then writes: a deferred `BEGIN` takes the write lock only at the first write, and if another connection committed after the transaction's first read, SQLite fails the write at once with `SQLITE_BUSY_SNAPSHOT` (`liteorm.ErrSerialization`), since waiting cannot help. A read-only transaction (`liteorm.TxOptions{ReadOnly: true}`) begins deferred and never waits for the writer. To choose another mode, set `TxLock` in the `gosqlite.Config` you pass to `sqlite.OpenConfig`. Even so, a contended SQLite write can outwait the busy timeout and fail with `liteorm.ErrLockTimeout`, which `IsRetryable` accepts, so wrapping write paths in `TransactionRetry` is a reasonable belt-and-suspenders even on SQLite. When you outgrow a single writer, the same code — locking reads included — runs against a server backend unchanged.

## See also

- [Sharing handles between goroutines](context-session.md#sharing-handles-between-goroutines) — what a `*DB`, a `*BoundTx` and an `Iter` sequence allow.
- [Transactions](transactions.md) — `Transaction`, `TransactionRetry`, savepoints, and running both front-ends on one tx.
- [Errors](errors.md) — `ErrSerialization`, `ErrDeadlock`, `ErrLockTimeout`, and `IsRetryable`.
- [Writing data](query-writing.md) — the `Update`/`Delete` builders and `Inc`/`RETURNING`.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org) and [`liteorm.org/query`](https://pkg.go.dev/liteorm.org/query).
