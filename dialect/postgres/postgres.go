// Package postgres is liteorm's Postgres backend over the NATIVE pgx/v5 API
// (pgxpool, not the database/sql shim), giving the binary protocol scan path and
// the native fast-paths (CopyFrom bulk, savepoints). It adapts pgx to liteorm's
// core contracts while keeping pgx types off the public surface: pgconn.CommandTag
// becomes liteorm.Result, pgconn.PgError is normalized to liteorm sentinels, and
// Scan (not Values) is the primary, leak-free read path.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Open creates a pgx connection pool for dsn, connects to the server, and
// returns a liteorm.DB on the Postgres dialect. A server that cannot be reached
// or refuses the credentials is an error from Open, and the pool is closed.
//
// Pool settings come from the DSN (pool_max_conns and the other pgxpool
// parameters) and from liteorm.WithPool, which overrides the DSN's where its
// values are non-zero.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	c := &conn{cfg: cfg}
	db := liteorm.New(c, sqlgen.Postgres, opts...) // applies WithPool to cfg
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, normalizeError(err)
	}
	c.open(pool)
	return db, nil
}

// pgxQuerier is the statement surface a pool, an acquired connection and a
// transaction share.
type pgxQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// runner runs statements on x and adapts the results to the core contracts,
// normalizing driver errors.
type runner struct{ x pgxQuerier }

func (r runner) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := r.x.Query(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &rowsAdapter{rows: rows}, nil
}

func (r runner) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	ct, err := r.x.Exec(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return result{ct: ct}, nil
}

// pgxSource is the surface a pool and an acquired connection share: statements,
// transactions and COPY.
type pgxSource interface {
	pgxQuerier
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

// source is a runner over a pool or an acquired connection that also begins
// transactions and bulk-inserts with COPY.
type source struct {
	runner
	src pgxSource
}

func newSource(src pgxSource) source { return source{runner: runner{x: src}, src: src} }

func (s source) Begin(ctx context.Context) (liteorm.Tx, error) {
	return s.BeginTx(ctx, liteorm.TxOptions{})
}

func (s source) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	o, err := pgTxOpts(opts)
	if err != nil {
		return nil, err
	}
	tx, err := s.src.BeginTx(ctx, o)
	if err != nil {
		return nil, normalizeError(err)
	}
	return newTxAdapter(tx), nil
}

// CopyFrom is the native bulk-insert fast path (Postgres COPY). The liteorm
// RowSource is shimmed to pgx.CopyFromSource so the driver type never appears in
// liteorm's public API. table is treated as a single unqualified identifier; a
// schema-qualified target is not supported on this path.
func (s source) CopyFrom(ctx context.Context, table string, columns []string, src liteorm.RowSource) (int64, error) {
	n, err := s.src.CopyFrom(ctx, pgx.Identifier{table}, columns, &copySource{src: src})
	return n, normalizeError(err)
}

// conn adapts a native *pgxpool.Pool to liteorm's contracts and capabilities.
// Open makes it over the pool's configuration, sizes that through SizePool, then
// builds the pool and hands it to open.
type conn struct {
	source
	cfg  *pgxpool.Config // the configuration the pool is built from; nil once it is
	pool *pgxpool.Pool
}

// open adopts pool, built from c.cfg.
func (c *conn) open(pool *pgxpool.Pool) {
	c.source, c.pool, c.cfg = newSource(pool), pool, nil
}

// SizePool applies the sizing of a liteorm.WithPool option to the configuration
// the pool is built from, satisfying liteorm.PoolSizer: maxOpen as MaxConns
// (capped at pgx's int32 range) and maxLifetime as MaxConnLifetime. pgx has no
// idle cap, so maxIdle is not applied. A zero value leaves that setting as the
// DSN has it. Once the pool is built it has no effect.
func (c *conn) SizePool(maxOpen, maxIdle int, maxLifetime time.Duration) {
	if c.cfg == nil {
		return
	}
	if maxOpen > 0 {
		c.cfg.MaxConns = int32(min(maxOpen, math.MaxInt32))
	}
	if maxLifetime > 0 {
		c.cfg.MaxConnLifetime = maxLifetime
	}
}

// Close closes the pool.
func (c *conn) Close() error { c.pool.Close(); return nil }

// RunOnConn acquires one connection from the pool, runs fn on it, and releases
// it, satisfying liteorm.ConnPinner. The pinned connection keeps the COPY fast
// path, so bulk inserts inside a pinned session use it too.
func (c *conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) error {
	pc, err := c.pool.Acquire(ctx)
	if err != nil {
		return normalizeError(err)
	}
	defer pc.Release()
	return fn(&pinnedConn{source: newSource(pc)})
}

// pinnedConn adapts one acquired pool connection to the core contracts.
type pinnedConn struct{ source }

// RunOnConn runs fn on the pinned connection itself.
func (p *pinnedConn) RunOnConn(_ context.Context, fn func(q liteorm.Querier) error) error {
	return fn(p)
}

// Stats maps the pgxpool statistics onto liteorm.PoolStats (satisfying
// liteorm.StatsProvider), so Postgres exposes pool health like the sql-backed
// dialects. pgx tracks acquire waits rather than per-reason idle closes, so
// MaxIdleTimeClosed is left zero.
func (c *conn) Stats() liteorm.PoolStats {
	s := c.pool.Stat()
	return liteorm.PoolStats{
		MaxOpenConnections: int(s.MaxConns()),
		OpenConnections:    int(s.TotalConns()),
		InUse:              int(s.AcquiredConns()),
		Idle:               int(s.IdleConns()),
		WaitCount:          s.EmptyAcquireCount(),
		WaitDuration:       s.EmptyAcquireWaitTime(),
		MaxIdleClosed:      s.MaxIdleDestroyCount(),
		MaxLifetimeClosed:  s.MaxLifetimeDestroyCount(),
	}
}

// pgTxOpts maps o to pgx options. An unknown isolation level is an error, and
// so is IsoSnapshot: Postgres has no SNAPSHOT level apart from the standard
// ones.
func pgTxOpts(o liteorm.TxOptions) (pgx.TxOptions, error) {
	var opt pgx.TxOptions
	switch o.IsoLevel {
	case liteorm.IsoDefault:
	case liteorm.IsoSerializable:
		opt.IsoLevel = pgx.Serializable
	case liteorm.IsoRepeatableRead:
		opt.IsoLevel = pgx.RepeatableRead
	case liteorm.IsoReadCommitted:
		opt.IsoLevel = pgx.ReadCommitted
	case liteorm.IsoReadUncommitted:
		opt.IsoLevel = pgx.ReadUncommitted
	case liteorm.IsoSnapshot:
		return opt, unsupported.Mark(errors.New("postgres: snapshot isolation is not supported"))
	default:
		return opt, fmt.Errorf("postgres: unknown isolation level %q", o.IsoLevel)
	}
	if o.ReadOnly {
		opt.AccessMode = pgx.ReadOnly
	}
	if o.Deferrable {
		opt.DeferrableMode = pgx.Deferrable
	}
	return opt, nil
}

// rowsAdapter wraps pgx.Rows as liteorm.Rows. CommandTag/FieldDescriptions/Conn
// are deliberately NOT exposed; Columns maps field-description names.
type rowsAdapter struct{ rows pgx.Rows }

func (r *rowsAdapter) Next() bool             { return r.rows.Next() }
func (r *rowsAdapter) Scan(dest ...any) error { return r.rows.Scan(dest...) }
func (r *rowsAdapter) Columns() ([]string, error) {
	fds := r.rows.FieldDescriptions()
	cols := make([]string, len(fds))
	for i, fd := range fds {
		cols[i] = fd.Name
	}
	return cols, nil
}
func (r *rowsAdapter) Close() error { r.rows.Close(); return nil }
func (r *rowsAdapter) Err() error   { return normalizeError(r.rows.Err()) }

// Values is advanced/best-effort: on pgx-native it may surface pgtype values for
// exotic columns. Prefer Scan.
func (r *rowsAdapter) Values() ([]any, error) { return r.rows.Values() }

// result wraps pgconn.CommandTag as liteorm.Result. It intentionally does NOT
// implement LastInsertIder — Postgres uses RETURNING instead.
type result struct{ ct pgconn.CommandTag }

func (r result) RowsAffected() int64 { return r.ct.RowsAffected() }

// txAdapter wraps pgx.Tx. Nested Begin uses pgx's native savepoint machinery,
// giving the uniform nested-Begin model the core expects.
type txAdapter struct {
	runner
	tx pgx.Tx
}

func newTxAdapter(tx pgx.Tx) *txAdapter { return &txAdapter{runner: runner{x: tx}, tx: tx} }

func (t *txAdapter) Begin(ctx context.Context) (liteorm.Tx, error) {
	inner, err := t.tx.Begin(ctx)
	if err != nil {
		return nil, normalizeError(err)
	}
	return newTxAdapter(inner), nil
}
func (t *txAdapter) Commit(ctx context.Context) error   { return normalizeError(t.tx.Commit(ctx)) }
func (t *txAdapter) Rollback(ctx context.Context) error { return normalizeError(t.tx.Rollback(ctx)) }

// copySource shims a liteorm.RowSource to pgx.CopyFromSource (method-identical).
type copySource struct{ src liteorm.RowSource }

func (c *copySource) Next() bool             { return c.src.Next() }
func (c *copySource) Values() ([]any, error) { return c.src.Values() }
func (c *copySource) Err() error             { return c.src.Err() }

// SQLSTATE codes liteorm classifies.
const (
	stateUniqueViolation     = "23505"
	stateForeignKeyViolation = "23503"
	stateNotNullViolation    = "23502"
	stateCheckViolation      = "23514"
	stateDeadlockDetected    = "40P01"
	stateSerialization       = "40001"
	stateLockNotAvailable    = "55P03" // lock_timeout or NOWAIT
	stateReadOnlyTransaction = "25006" // a read-only transaction or a hot standby
)

// sentinelByState maps a SQLSTATE to its liteorm sentinel.
var sentinelByState = map[string]error{
	stateUniqueViolation:     liteorm.ErrUnique,
	stateForeignKeyViolation: liteorm.ErrForeignKey,
	stateNotNullViolation:    liteorm.ErrNotNull,
	stateCheckViolation:      liteorm.ErrCheck,
	stateDeadlockDetected:    liteorm.ErrDeadlock,
	stateSerialization:       liteorm.ErrSerialization,
	stateLockNotAvailable:    liteorm.ErrLockTimeout,
	stateReadOnlyTransaction: liteorm.ErrReadOnly,
}

// normalizeError maps pgconn.PgError SQLSTATEs to liteorm sentinels, dual-wrapping
// so both errors.Is (sentinel) and errors.As (driver error) stay reachable. pgx
// already proxies sql.ErrNoRows, so liteorm.ErrNoRows works unchanged.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		return sqlerr.Classify(sentinelByState, pg.Code, err)
	}
	return err
}

// Compile-time checks against the core contracts and capabilities.
var (
	_ liteorm.Querier       = (*conn)(nil)
	_ liteorm.Beginner      = (*conn)(nil)
	_ liteorm.BulkInserter  = (*conn)(nil)
	_ liteorm.ConnPinner    = (*conn)(nil)
	_ liteorm.Querier       = (*pinnedConn)(nil)
	_ liteorm.Beginner      = (*pinnedConn)(nil)
	_ liteorm.ConnPinner    = (*pinnedConn)(nil)
	_ liteorm.BulkInserter  = (*pinnedConn)(nil)
	_ liteorm.StatsProvider = (*conn)(nil)
	_ liteorm.PoolSizer     = (*conn)(nil)
	_ liteorm.Tx            = (*txAdapter)(nil)
	_ liteorm.Rows          = (*rowsAdapter)(nil)
	_ liteorm.Result        = result{}
)
