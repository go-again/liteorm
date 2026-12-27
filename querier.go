// Package liteorm is the driver-free core of LiteORM: the [DB] and [Tx]
// handles (both a [Session]) that the query and orm front-ends run against,
// transactions ([DB.Begin], [Transaction], [TransactionRetry]), the options a
// backend's Open takes ([WithLogger], [WithLogArgs], [WithObserver], [WithPool],
// [WithStrictScan], [WithNullAsZero], [WithOptionalRowLocks], [WithClock]), and the
// normalized error sentinels ([ErrNoRows], [ErrUnique], [ErrUnsupported], …) every
// backend reports. A
// *DB comes from a backend's Open (liteorm.org/dialect/sqlite, postgres, mysql or
// mssql); the core itself imports no driver, and no driver type appears in its API.
//
// # For backend authors
//
// A backend implements [Querier] (with [Rows] and [Result]) and, where its
// database can, [Beginner] and [BackendTx] and the capability interfaces
// ([LastInsertIder], [BulkInserter] with [RowSource], [StatsProvider],
// [PoolSizer], [Pinger], [ConnPinner]); the front-ends type-assert for each capability
// and fall back without it. [New] wraps the backend's Querier and dialect into
// a *DB. A backend package that derives a handle from a session (a pinned
// connection, a native accessor) reads its plumbing through [DB.Querier],
// [DB.Logger], [DB.LogArgs], [DB.Observers], [DB.StrictScan], [DB.NullAsZero],
// [DB.OptionalRowLocks] and [DB.Now] and passes the same settings on, so the derived handle logs, observes,
// scans and tells the time as the DB does; [NewPlan] builds a [Plan] from a
// backend's own EXPLAIN output.
package liteorm

import (
	"context"
	"log/slog"

	"liteorm.org/dialect"
)

// Querier is the lean core every backend implements. No driver type appears in
// the signature.
type Querier interface {
	// Query runs a statement that returns rows.
	Query(ctx context.Context, query string, args ...any) (Rows, error)
	// Exec runs a statement that returns no rows.
	Exec(ctx context.Context, query string, args ...any) (Result, error)
}

// Rows is the driver-neutral row cursor. Scan is the primary, leak-free path;
// Values is advanced/best-effort (on the pgx-based Postgres backend it may
// surface driver types for exotic columns).
type Rows interface {
	// Next advances to the next row, reporting false at the end or on error.
	Next() bool
	// Scan copies the current row's columns into dest.
	Scan(dest ...any) error
	// Columns returns the result's column names.
	Columns() ([]string, error)
	// Close releases the cursor; it is safe to call more than once.
	Close() error
	// Err returns the error that ended iteration, if any.
	Err() error
	// Values returns the current row's columns as Go values.
	Values() ([]any, error)
}

// Result abstracts pgconn.CommandTag and database/sql.Result. RowsAffected is
// first-class; LastInsertId is the optional LastInsertIder capability.
type Result interface {
	// RowsAffected is the number of rows the statement matched.
	RowsAffected() int64
}

// IsoLevel is a transaction isolation level. The zero value, IsoDefault,
// begins the transaction at the backend's default level. Any value other than
// the constants below is an error from BeginTx.
type IsoLevel string

// IsoDefault, the zero value, begins the transaction at the backend's default
// isolation level.
const IsoDefault IsoLevel = ""

// The standard SQL isolation levels. A backend runs a level it does not
// implement at the next stricter one it does: Postgres runs read uncommitted as
// read committed, and a SQLite transaction is always serializable.
const (
	// IsoReadUncommitted may read rows other transactions have not committed.
	IsoReadUncommitted IsoLevel = "read uncommitted"
	// IsoReadCommitted reads only committed rows, as of each statement.
	IsoReadCommitted IsoLevel = "read committed"
	// IsoRepeatableRead reads the same values each time the transaction reads
	// a row again.
	IsoRepeatableRead IsoLevel = "repeatable read"
	// IsoSerializable runs the transaction as if no other ran concurrently; a
	// conflict fails with ErrSerialization or ErrDeadlock.
	IsoSerializable IsoLevel = "serializable"
)

// IsoSnapshot is SQL Server's SNAPSHOT isolation: the transaction reads the
// data as committed when it began, and an update of a row another transaction
// changed since then fails with ErrSerialization. The database must allow it
// (ALTER DATABASE … SET ALLOW_SNAPSHOT_ISOLATION ON); otherwise the first
// statement fails. It is an error from BeginTx on a backend whose dialect lacks
// dialect.FeatSnapshotIsolation (SQLite, Postgres, MySQL).
const IsoSnapshot IsoLevel = "snapshot"

// TxOptions configures a transaction.
type TxOptions struct {
	// IsoLevel is the isolation level; the zero value, IsoDefault, is the
	// backend default. It applies to this transaction only: its connection is
	// back at the default level once the transaction ends.
	IsoLevel IsoLevel
	// ReadOnly begins a transaction that refuses writes on Postgres, MySQL and
	// a local SQLite database (where the connection is query-only until the
	// transaction ends); a write fails with ErrReadOnly. SQL Server has no
	// read-only transactions and a remote SQLite session cannot make one
	// refuse writes, so BeginTx returns an error matching ErrUnsupported on
	// both.
	ReadOnly bool
	// Deferrable begins a DEFERRABLE transaction on Postgres: combined with
	// IsoSerializable and ReadOnly, the transaction waits for a snapshot that
	// cannot fail with a serialization error. The other backends have no
	// deferrable transactions and return an error from BeginTx.
	Deferrable bool
}

// Beginner is implemented by backends that support transactions. A transaction ends with
// the context it began with: when that is done, it is rolled back and its connection given
// back, and Commit returns an error matching the context's.
type Beginner interface {
	// Begin starts a transaction with the default options.
	Begin(ctx context.Context) (BackendTx, error)
	// BeginTx starts a transaction with opts, or returns an error for an
	// option the backend cannot honor.
	BeginTx(ctx context.Context, opts TxOptions) (BackendTx, error)
}

// BackendTx is a backend's transaction. Nested Begin is a savepoint, uniform across backends.
// A program is given a *[Tx], which wraps one.
type BackendTx interface {
	Querier
	// Begin starts a nested transaction: a savepoint inside this one. Ending a
	// savepoint also ends every savepoint begun after it in the transaction:
	// Rollback undoes their work too, Commit keeps it. The methods of an ended
	// savepoint or transaction return an error matching sql.ErrTxDone.
	Begin(ctx context.Context) (BackendTx, error)
	// Commit commits the transaction, or releases the savepoint of a nested one.
	Commit(ctx context.Context) error
	// Rollback rolls the transaction back, or back to the savepoint of a
	// nested one.
	Rollback(ctx context.Context) error
}

// Session is a query-executing handle that knows its dialect and logger: both
// *DB and *Tx satisfy it, so the front-ends work identically on a
// connection or inside a transaction.
type Session interface {
	Querier
	// Dialect is the SQL dialect statements on this handle are built for.
	Dialect() dialect.Dialect
	// Logger is the logger statements on this handle are logged to.
	Logger() *slog.Logger
}
