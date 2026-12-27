package liteorm

// WithOptionalRowLocks makes a query with a row lock (ForUpdate, ForNoKeyUpdate, ForShare,
// ForKeyShare, SkipLocked, NoWait) run without the lock on a database that has no row locks,
// which is SQLite. The default is false, and such a query is an error there.
//
// It is for a program that runs on SQLite and on a database server, and locks a row so
// that nothing changes it between a read and a write. On a local SQLite database a
// read-write transaction has that without a lock: the database has one writer at a time,
// and the transaction becomes it when it begins.
//
// What else a lock does, SQLite doesn't gain:
//
//   - NoWait doesn't make the query fail at once, and SkipLocked skips no row. Inside a
//     read-write transaction nobody else holds a row. The waiting is done where the
//     transaction begins: a second one waits there until the first has ended, and fails
//     with ErrLockTimeout after the busy timeout. Workers that share a queue through
//     SkipLocked take turns instead of working side by side.
//   - Outside a transaction, and in a read-only one, the query is a plain read: it also
//     returns rows that another transaction is working on. So does an Exists that asks
//     with SkipLocked whether a row is free.
//   - A transaction that begins without the write lock, because the database is opened
//     with the deferred transaction lock, is a remote session or the transaction is
//     begun by other code, holds off nobody until it writes. If another one has written
//     since its first read, that write fails with a retryable error; the other's change
//     is not overwritten.
//
// The setting changes nothing on a database that has row locks, where a lock it can't
// take, such as one on a compound query on Postgres, stays an error. An aggregate (Count,
// Sum, …), an arm of a Union and a scope of a write refuse a lock on every database, with
// the setting too.
//
// Transactions started from the DB and handles pinned to one of its connections
// carry the setting. The query builder finds it through the session's
// OptionalRowLocks method, so a Session of your own that wraps a DB has to pass
// that method on.
func WithOptionalRowLocks(v bool) Option { return func(db *DB) { db.optionalRowLocks = v } }

// OptionalRowLocks reports whether a row lock is left out on a database that has none:
// the WithOptionalRowLocks setting.
func (db *DB) OptionalRowLocks() bool { return db.optionalRowLocks }

// OptionalRowLocks reports the WithOptionalRowLocks setting of the DB the transaction
// was started from.
func (t *BoundTx) OptionalRowLocks() bool { return t.optionalRowLocks }
