package liteorm

import (
	"context"
	"errors"
	"time"

	"liteorm.org/internal/unsupported"
)

// Capability interfaces are demand-driven: a backend implements one only when it
// can, and the front-ends type-assert for it and fall back otherwise. SQLite and
// MySQL results carry a usable LastInsertIder; the Postgres backend implements BulkInserter
// (native COPY) and adds LISTEN/NOTIFY; every bundled backend implements
// StatsProvider, PoolSizer, Pinger and ConnPinner. RETURNING/OUTPUT is reached directly via
// Query, gated by the dialect's Feature bits, so it needs no interface.

// LastInsertIder is the last-insert id of a write's Result. It is meaningful
// only where the dialect advertises dialect.FeatLastInsertID (SQLite, MySQL);
// Postgres and SQL Server return inserted keys through RETURNING and OUTPUT.
// A Result may satisfy the interface without a usable id: the results of every
// database/sql-based backend do, and on SQL Server the method returns an error.
// Gate on the dialect's feature, not on the type assertion.
type LastInsertIder interface {
	// LastInsertId returns the key the database assigned to the inserted row.
	LastInsertId() (int64, error)
}

// RowSource is a stream of rows for a bulk insert, with no driver type in its
// signature.
type RowSource interface {
	// Next advances to the next row, reporting false when the rows run out.
	Next() bool
	// Values returns the current row's values, in the insert's column order.
	Values() ([]any, error)
	// Err returns the error that ended the stream, if any.
	Err() error
}

// BulkInserter is the bulk-insert fast path: the Postgres backend implements it
// with native COPY. Where a backend does not, the query layer falls back to
// chunked multi-row VALUES.
type BulkInserter interface {
	// CopyFrom inserts every row of src into columns of table and returns how
	// many it inserted. When it can't write to these columns it returns an error
	// that matches ErrUnsupported and has read no row of src; the query layer then
	// inserts the rows with multi-row VALUES.
	CopyFrom(ctx context.Context, table string, columns []string, src RowSource) (int64, error)
}

// PoolStats is liteorm's driver-neutral mirror of database/sql.DBStats, so the
// public surface reports connection-pool health without binding callers to
// database/sql (a backend may be pgx-based). Fields match DBStats one-for-one.
type PoolStats struct {
	MaxOpenConnections int           // configured max; 0 = unlimited
	OpenConnections    int           // in use + idle
	InUse              int           // currently in use
	Idle               int           // idle in the pool
	WaitCount          int64         // total connections waited for
	WaitDuration       time.Duration // total time blocked waiting for a connection
	MaxIdleClosed      int64         // closed due to SetMaxIdleConns
	MaxIdleTimeClosed  int64         // closed due to SetConnMaxIdleTime
	MaxLifetimeClosed  int64         // closed due to SetConnMaxLifetime
}

// StatsProvider is implemented by backends whose driver exposes connection-pool
// statistics — every database/sql-based backend (SQLite, MySQL, SQL Server) and the
// pgx-pool Postgres backend. DB.Stats() type-asserts for it and reports whether
// stats are available.
type StatsProvider interface {
	// Stats returns the pool's current statistics.
	Stats() PoolStats
}

// PoolSizer is implemented by backends whose connection pool can be sized: the
// SQLite, MySQL and SQL Server backends size their database/sql pool, and the
// Postgres backend the configuration it builds its pgx pool from. New calls
// SizePool with the limits of a WithPool option, and a backend whose pool is built after New returns applies
// them when it builds it.
type PoolSizer interface {
	// SizePool applies limits to the pool; no field is negative, and a zero one
	// leaves that setting as it is.
	SizePool(limits PoolLimits)
}

// Pinger is implemented by backends that can check their connection to the
// database. Every bundled backend does, on its pool and on a pinned connection.
type Pinger interface {
	// Ping makes one round trip to the database, opening a connection if there is
	// none, and returns the error of a database that doesn't answer.
	Ping(ctx context.Context) error
}

// ConnPinner is implemented by backends that can run work on one dedicated
// connection of their pool. RunOnConn takes a connection, calls fn with a
// Querier bound to exactly that connection (a Beginner too, so transactions
// started on it stay on it), and returns the connection to the pool when fn
// returns, ending first the rows and transactions fn left open; a use of the
// Querier after that is an error wrapping sql.ErrConnDone. It is what
// connection-scoped state needs: SQLite pragmas such as foreign_keys, session
// settings, temporary tables. The SQLite, MySQL, SQL Server and Postgres
// backends implement it; a handle that is already pinned runs fn on itself. The
// pinned Querier keeps the backend's fast paths (the Postgres one is a
// BulkInserter too, so query.Repo.InsertMany still uses COPY).
type ConnPinner interface {
	// RunOnConn calls fn with a Querier bound to one connection, taken from the
	// pool for the duration of the call, and returns fn's error.
	RunOnConn(ctx context.Context, fn func(q Querier) error) error
}

// ErrNoConnPinning is returned by DB.RunPinned when the backend does not
// implement ConnPinner. It matches ErrUnsupported.
var ErrNoConnPinning = unsupported.Mark(errors.New("liteorm: backend cannot pin a connection"))

// ErrNoPing is returned by DB.Ping when the backend does not implement Pinger. It
// matches ErrUnsupported.
var ErrNoPing = unsupported.Mark(errors.New("liteorm: backend cannot ping its database"))

// ErrNoTransactions is returned by DB.Begin, DB.BeginTx and everything built on
// them (Transaction, TransactionRetry) when the backend does not implement
// Beginner. It matches ErrUnsupported.
var ErrNoTransactions = unsupported.Mark(errors.New("liteorm: backend does not support transactions"))

// RunPinned runs fn with a *DB bound to one dedicated connection of db's pool,
// carrying db's dialect, logger and observers, and returns the connection to
// the pool when fn returns. Every statement fn runs through pinned uses that
// same connection, so connection-scoped state set by one statement is seen by
// the next. It returns ErrNoConnPinning if the backend is not a ConnPinner.
//
// fn's transactions and rows do not outlive it. When fn returns, rows it left
// open are closed and a transaction it left open is rolled back; since that
// loses the transaction's writes, RunPinned then returns an error if fn returned
// none. Using pinned after fn has returned is an error wrapping
// sql.ErrConnDone.
func (db *DB) RunPinned(ctx context.Context, fn func(pinned *DB) error) error {
	p, ok := db.q.(ConnPinner)
	if !ok {
		return ErrNoConnPinning
	}
	return p.RunOnConn(ctx, func(q Querier) error {
		return fn(&DB{handle: db.handle, q: q})
	})
}
