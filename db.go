package liteorm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/unsupported"
)

// DB is the primary handle: a backend Querier paired with its Dialect and a
// logger. Constructed by a backend's Open (e.g. sqlite.Open), never globally —
// liteorm has no global default DB by design.
//
// A *DB is safe for concurrent use by multiple goroutines, as long as the
// backend's connections come from a pool (every bundled backend's do). The
// handle DB.RunPinned passes to its callback is the exception: it runs on one
// connection, so use it from one goroutine at a time.
type DB struct {
	handle
	q    Querier
	pool *PoolLimits // the WithPool request, applied by New
}

// handle is what a DB and every handle derived from it (a transaction, a
// savepoint, a pinned connection) share: the dialect, the per-statement
// observability, the scan settings and the clock. A derived handle copies it whole.
type handle struct {
	d dialect.Dialect
	stmtObs
	strictScan       bool             // the WithStrictScan setting
	nullAsZero       bool             // the WithNullAsZero setting
	optionalRowLocks bool             // the WithOptionalRowLocks setting
	clock            func() time.Time // the WithClock setting; nil is the real clock
}

// query runs a query on q, invoking the observers around it and logging it
// when the logger is debug-enabled. An observed query is read up to its first
// row, since some drivers report a failed statement only there.
func (h *handle) query(ctx context.Context, q Querier, query string, args []any) (Rows, error) {
	if !h.active(ctx) {
		return q.Query(ctx, query, args...)
	}
	obsCtx, ev := h.begin(ctx, OpQuery, query, args)
	stmtCtx, release := statementContext(ctx, obsCtx)
	rows, err := q.Query(stmtCtx, query, args...)
	failure := err
	if err == nil && rows != nil {
		rows = startRows(rows)
		failure = rows.Err() // the caller finds it there too, as without an observer
	}
	rows = release(rows)
	// An observer that panics takes the rows from the caller, who would close them.
	ended := false
	defer func() {
		if !ended && rows != nil {
			_ = rows.Close()
		}
	}()
	h.end(obsCtx, ev, failure, -1)
	ended = true
	return rows, err
}

// exec runs a statement on q, invoking the observers around it and logging it,
// with the rows it affected, when the logger is debug-enabled.
func (h *handle) exec(ctx context.Context, q Querier, query string, args []any) (Result, error) {
	if !h.active(ctx) {
		return q.Exec(ctx, query, args...)
	}
	ctx, ev := h.begin(ctx, OpExec, query, args)
	res, err := q.Exec(ctx, query, args...)
	rows := int64(-1)
	if res != nil {
		rows = res.RowsAffected()
	}
	h.end(ctx, ev, err, rows)
	return res, err
}

// Option configures a DB at construction.
type Option func(*DB)

// WithLogger sets the slog.Logger used for statement logging. liteorm logs every
// statement at debug level, so logging is silent unless l is enabled for
// slog.LevelDebug. Use a JSON/text handler for structured logs or the colored
// handler in liteorm.org/log for development.
func WithLogger(l *slog.Logger) Option {
	if l == nil { // a nil logger would panic on every statement's Enabled check
		l = slog.New(slog.DiscardHandler)
	}
	return func(db *DB) { db.log = l }
}

// WithLogArgs controls whether bind-argument values are included in statement
// logs. Default true (values are shown, which is what makes a statement
// traceable); pass false to log only the argument count when values may be
// sensitive.
func WithLogArgs(v bool) Option { return func(db *DB) { db.logArgs = v } }

// WithObserver registers observers invoked around every statement on the DB, on
// any transaction started from it, around its BEGIN and COMMIT or ROLLBACK, and on any handle pinned to one of its
// connections — the seam for tracing, metrics, or audit.
// Observers run independently of statement logging (no log level gates them).
// Multiple WithObserver options accumulate, in registration order. Note an
// observer receives the real bind arguments in QueryEvent.Args regardless of
// WithLogArgs — that flag redacts only the statement log; redact in the observer
// if it forwards arguments to a sensitive sink.
func WithObserver(o ...Observer) Option {
	return func(db *DB) { db.observers = append(db.observers, o...) }
}

// PoolLimits are the limits WithPool sets on a backend's connection pool. A zero
// or negative field leaves that setting as the driver, or the backend's own
// configuration (a gosqlite.Config, a pgxpool.Config, a Postgres DSN), has it.
type PoolLimits struct {
	MaxOpen     int           // the most connections open at once
	MaxIdle     int           // the most connections kept idle
	MaxLifetime time.Duration // how long a connection is reused before it is closed
	MaxIdleTime time.Duration // how long a connection may stay idle before it is closed
}

// WithPool limits the backend's connection pool. The last WithPool given wins,
// whole: its zero fields do not keep what an earlier one set.
//
// The SQLite, Postgres, MySQL and SQL Server backends honor it. The pgx pool
// behind Postgres has no cap on idle connections, so MaxIdle has no effect
// there: it keeps released connections, up to MaxOpen, until MaxIdleTime closes
// them. A backend that cannot size its pool (it is not a PoolSizer) logs a
// warning and opens with its default pool.
func WithPool(limits PoolLimits) Option {
	limits = PoolLimits{
		MaxOpen:     max(limits.MaxOpen, 0),
		MaxIdle:     max(limits.MaxIdle, 0),
		MaxLifetime: max(limits.MaxLifetime, 0),
		MaxIdleTime: max(limits.MaxIdleTime, 0),
	}
	return func(db *DB) { db.pool = &limits }
}

// New wraps a backend Querier + Dialect into a DB. Backends call this from Open.
// When opts carry WithPool, New sizes q's pool through PoolSizer before it
// returns.
func New(q Querier, d dialect.Dialect, opts ...Option) *DB {
	db := &DB{q: q, handle: handle{d: d, stmtObs: stmtObs{log: slog.Default(), logArgs: true}}}
	for _, o := range opts {
		o(db)
	}
	if p := db.pool; p != nil {
		db.pool = nil
		if ps, ok := q.(PoolSizer); ok {
			ps.SizePool(*p)
		} else {
			db.log.Warn("liteorm: the backend cannot size its connection pool; WithPool has no effect", "backend", fmt.Sprintf("%T", q))
		}
	}
	return db
}

// Dialect returns the backend's SQL dialect.
func (db *DB) Dialect() dialect.Dialect { return db.d }

// Logger returns the configured logger.
func (db *DB) Logger() *slog.Logger { return db.log }

// LogArgs reports whether bind-argument values are included in statement logs
// (the WithLogArgs setting). A backend that binds a DB to a specific connection
// propagates it alongside Logger, so the bound handle logs identically.
func (db *DB) LogArgs() bool { return db.logArgs }

// Observers returns a copy of the observers registered with WithObserver, in
// registration order. A backend that binds a DB to a specific connection passes
// them on with WithObserver alongside Logger and LogArgs, so every statement on
// the bound handle reaches the same observers.
func (db *DB) Observers() []Observer { return slices.Clone(db.observers) }

// Querier exposes the underlying backend Querier (for capability type-asserts).
func (db *DB) Querier() Querier { return db.q }

// Query runs a query, invoking any registered observers around it and
// logging it (with timing + source location) when the logger is debug-enabled.
func (db *DB) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	return db.query(ctx, db.q, query, args)
}

// Exec runs a statement, invoking any registered observers around it and
// logging it (with timing, rows affected, and source location) when the logger
// is debug-enabled.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	return db.exec(ctx, db.q, query, args)
}

// Begin starts a transaction, which lasts no longer than ctx: when ctx ends, it is rolled
// back, whatever context its statements and its Commit have. It returns ErrNoTransactions
// if the backend is not a Beginner.
func (db *DB) Begin(ctx context.Context) (*Tx, error) {
	return db.BeginTx(ctx, TxOptions{})
}

// BeginTx is Begin with options. It returns ErrNoTransactions if
// the backend is not a Beginner.
func (db *DB) BeginTx(ctx context.Context, opts TxOptions) (*Tx, error) {
	b, ok := db.q.(Beginner)
	if !ok {
		return nil, ErrNoTransactions
	}
	return db.beginTx(ctx, false, func(ctx context.Context) (BackendTx, error) { return b.BeginTx(ctx, opts) })
}

// Stats returns connection-pool statistics if the backend exposes them (a
// StatsProvider). The second result is false for backends without a pool. Stats
// are a database-level property, so this lives on *DB, not on a transaction.
func (db *DB) Stats() (PoolStats, bool) {
	if sp, ok := db.q.(StatsProvider); ok {
		return sp.Stats(), true
	}
	return PoolStats{}, false
}

// Ping checks that the database answers, with one round trip on a connection of the
// pool: a health check, or a wait at startup for a server that isn't ready yet.
// Bound how long it may take with ctx. It is no statement, so it reaches neither
// the observers nor the statement log. It returns ErrNoPing if the backend is not a
// Pinger.
func (db *DB) Ping(ctx context.Context) error {
	p, ok := db.q.(Pinger)
	if !ok {
		return ErrNoPing
	}
	return p.Ping(ctx)
}

// Close closes the backend if it is an io.Closer.
func (db *DB) Close() error {
	if c, ok := db.q.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// Tx is a transaction bound to its dialect + logger, so the front-ends
// (which take a Session) work identically inside a transaction.
//
// A transaction runs on one connection, so a Tx, and anything derived from
// it (a nested transaction, a query builder, a Repo, the rows of a query), is
// for one goroutine at a time.
type Tx struct {
	handle
	tx BackendTx
	// managed marks the transaction Transaction passes to its callback, which
	// the callback must not end itself; nil otherwise.
	managed   *managedTx
	savepoint bool // a nested transaction
	over      bool // it has ended, so ending it again is no event
}

// Dialect returns the transaction's dialect.
func (t *Tx) Dialect() dialect.Dialect { return t.d }

// Logger returns the transaction's logger.
func (t *Tx) Logger() *slog.Logger { return t.log }

// LogArgs reports whether bind-argument values are included in the
// transaction's statement logs: the WithLogArgs setting of the DB it was
// started from.
func (t *Tx) LogArgs() bool { return t.logArgs }

// Query runs a query inside the transaction, under the same observers and
// logging as the DB it was started from.
func (t *Tx) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	return t.query(ctx, t.tx, query, args)
}

// Exec runs a statement inside the transaction, under the same observers
// and logging as the DB it was started from.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	return t.exec(ctx, t.tx, query, args)
}

// Querier exposes the backend's transaction, for a type assertion on what it can do
// beyond the BackendTx contract, as DB.Querier does for the backend.
func (t *Tx) Querier() Querier { return t.tx }

// Begin opens a nested transaction (a savepoint), uniform across backends.
func (t *Tx) Begin(ctx context.Context) (*Tx, error) {
	return t.beginTx(ctx, true, t.tx.Begin)
}

// BeginTx opens a nested transaction as Begin does. A savepoint runs with the
// isolation level and the access mode of the transaction it is in, so options
// other than the zero TxOptions are an error that matches ErrUnsupported.
func (t *Tx) BeginTx(ctx context.Context, opts TxOptions) (*Tx, error) {
	if opts != (TxOptions{}) {
		return nil, unsupported.Mark(errors.New("liteorm: a nested transaction is a savepoint and takes no options: set them where the outermost transaction begins"))
	}
	return t.Begin(ctx)
}

// Commit commits the transaction (or releases the savepoint). When the connection fails before
// the database answers, the error matches ErrUnknownResult. On the transaction that
// Transaction passes to its callback, and on one that other code began (see DB.WrapTx),
// it does nothing but return an error that matches ErrManagedTransaction.
func (t *Tx) Commit(ctx context.Context) error {
	if t.managed != nil {
		return t.managed.refuse()
	}
	return t.finish(ctx, OpCommit, t.tx.Commit)
}

// Rollback rolls back the transaction (or to the savepoint). On the transaction that
// Transaction passes to its callback, and on one that other code began (see DB.WrapTx),
// it does nothing but return an error that matches ErrManagedTransaction.
func (t *Tx) Rollback(ctx context.Context) error {
	if t.managed != nil {
		return t.managed.refuse()
	}
	return t.finish(ctx, OpRollback, t.tx.Rollback)
}

// Compile-time checks that the handles satisfy Session.
var (
	_ Session = (*DB)(nil)
	_ Session = (*Tx)(nil)
)
