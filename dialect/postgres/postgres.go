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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open creates a pgx connection pool for dsn, connects to the server, and
// returns a liteorm.DB on the Postgres dialect. A server that cannot be reached
// or refuses the credentials is an error from Open, and the pool is closed.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, normalizeError(err)
	}
	return liteorm.New(&conn{pool: pool}, sqlgen.Postgres, opts...), nil
}

// conn adapts a native *pgxpool.Pool to liteorm's contracts and capabilities.
type conn struct {
	pool *pgxpool.Pool
}

func (c *conn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := c.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &rowsAdapter{rows: rows}, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	ct, err := c.pool.Exec(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return result{ct: ct}, nil
}

func (c *conn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return c.BeginTx(ctx, liteorm.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	o, err := pgTxOpts(opts)
	if err != nil {
		return nil, err
	}
	tx, err := c.pool.BeginTx(ctx, o)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &txAdapter{tx: tx}, nil
}

// Close closes the pool.
func (c *conn) Close() error { c.pool.Close(); return nil }

// RunOnConn acquires one connection from the pool, runs fn on it, and releases
// it, satisfying liteorm.ConnPinner.
func (c *conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) error {
	pc, err := c.pool.Acquire(ctx)
	if err != nil {
		return normalizeError(err)
	}
	defer pc.Release()
	return fn(&pinnedConn{pc: pc})
}

// pinnedConn adapts one acquired pool connection to the core contracts.
type pinnedConn struct{ pc *pgxpool.Conn }

func (p *pinnedConn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := p.pc.Query(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &rowsAdapter{rows: rows}, nil
}

func (p *pinnedConn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	ct, err := p.pc.Exec(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return result{ct: ct}, nil
}

func (p *pinnedConn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return p.BeginTx(ctx, liteorm.TxOptions{})
}

func (p *pinnedConn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	o, err := pgTxOpts(opts)
	if err != nil {
		return nil, err
	}
	tx, err := p.pc.BeginTx(ctx, o)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &txAdapter{tx: tx}, nil
}

// CopyFrom is the COPY bulk-insert fast path on the pinned connection, so bulk
// inserts inside a pinned session keep it (see conn.CopyFrom).
func (p *pinnedConn) CopyFrom(ctx context.Context, table string, columns []string, src liteorm.RowSource) (int64, error) {
	n, err := p.pc.CopyFrom(ctx, pgx.Identifier{table}, columns, &copySource{src: src})
	return n, normalizeError(err)
}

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

// CopyFrom is the native bulk-insert fast path (Postgres COPY). The liteorm
// RowSource is shimmed to pgx.CopyFromSource so the driver type never appears in
// liteorm's public API. table is treated as a single unqualified identifier; a
// schema-qualified target is not supported on this path.
func (c *conn) CopyFrom(ctx context.Context, table string, columns []string, src liteorm.RowSource) (int64, error) {
	n, err := c.pool.CopyFrom(ctx, pgx.Identifier{table}, columns, &copySource{src: src})
	return n, normalizeError(err)
}

// pgTxOpts maps o to pgx options. An unknown isolation level is an error, and
// so is LevelSnapshot: Postgres has no SNAPSHOT level apart from the standard
// ones.
func pgTxOpts(o liteorm.TxOptions) (pgx.TxOptions, error) {
	var opt pgx.TxOptions
	switch o.IsoLevel {
	case "":
	case liteorm.LevelSerializable:
		opt.IsoLevel = pgx.Serializable
	case liteorm.LevelRepeatableRead:
		opt.IsoLevel = pgx.RepeatableRead
	case liteorm.LevelReadCommitted:
		opt.IsoLevel = pgx.ReadCommitted
	case liteorm.LevelReadUncommitted:
		opt.IsoLevel = pgx.ReadUncommitted
	case liteorm.LevelSnapshot:
		return opt, errors.New("postgres: snapshot isolation is not supported")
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
type txAdapter struct{ tx pgx.Tx }

func (t *txAdapter) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := t.tx.Query(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &rowsAdapter{rows: rows}, nil
}
func (t *txAdapter) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	ct, err := t.tx.Exec(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return result{ct: ct}, nil
}
func (t *txAdapter) Begin(ctx context.Context) (liteorm.Tx, error) {
	inner, err := t.tx.Begin(ctx)
	if err != nil {
		return nil, normalizeError(err)
	}
	return &txAdapter{tx: inner}, nil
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
	stateUniqueViolation:     liteorm.ErrUniqueViolation,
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
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return sqlerr.Classify(sentinelByState, pg.Code, err)
	}
	return err
}

// Compile-time checks against the core contracts and capabilities.
var (
	_ liteorm.Querier      = (*conn)(nil)
	_ liteorm.Beginner     = (*conn)(nil)
	_ liteorm.BulkInserter = (*conn)(nil)
	_ liteorm.ConnPinner   = (*conn)(nil)
	_ liteorm.Querier      = (*pinnedConn)(nil)
	_ liteorm.Beginner     = (*pinnedConn)(nil)
	_ liteorm.ConnPinner   = (*pinnedConn)(nil)
	_ liteorm.BulkInserter = (*pinnedConn)(nil)
	_ liteorm.Tx           = (*txAdapter)(nil)
	_ liteorm.Rows         = (*rowsAdapter)(nil)
	_ liteorm.Result       = result{}
)
