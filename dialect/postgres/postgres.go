// Package postgres is liteorm's Postgres backend over the NATIVE pgx/v5 API
// (pgxpool, not the database/sql shim), giving the binary protocol scan path and
// the native fast-paths (CopyFrom bulk, savepoints). It adapts pgx to liteorm's
// core contracts while keeping pgx types off the public surface: pgconn.CommandTag
// becomes liteorm.Result, pgconn.PgError is normalized to liteorm sentinels, and
// Scan (not Values) is the primary, leak-free read path.
package postgres

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/invalidarg"
	"liteorm.org/internal/openrows"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/savepoint"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// Open creates a pgx connection pool for dsn, connects to the server, and
// returns a liteorm.DB on the Postgres dialect. A server that cannot be reached
// or refuses the credentials is an error from Open, and the pool is closed. Open
// also asks the server its version, for what only newer servers have
// (dialect.FeatReturningOld); if that fails it logs a warning and takes the server
// for an older one.
//
// A TIMESTAMP column holds the wall clock of the times written to it in UTC, or in the zone
// of WithTimestampLocation. The TimeZone of the DSN doesn't change that.
//
// Pool settings come from the DSN (pool_max_conns and the other pgxpool
// parameters) and from liteorm.WithPool, which overrides the DSN's where its
// values are non-zero.
//
// A value is stored and compared alike in every query mode of pgx (the DSN's
// default_query_exec_mode). In the modes exec and simple_protocol a statement with an
// argument other than a string, a number or a boolean first asks the server for the types
// of its parameters, once on each connection, as pgx's mode cache_describe does.
//
// Close on the returned DB waits until every connection taken from the pool is
// back: until each open transaction, unclosed Rows and running RunPinned callback
// has ended, and whatever took a connection from Pool has released it. End them before
// Close, which takes no context and has no timeout; no new statement can take a connection
// meanwhile. A transaction also ends with the context it began with, but Rows whose context
// ended still need their Close. A Listener has a connection of its own, which Close leaves
// open.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	return OpenConfig(ctx, cfg, opts...)
}

// OpenConfig is Open for a pool configuration, for what a DSN cannot carry: a
// *tls.Config with an embedded CA, a password fetched for each connection
// (BeforeConnect), a tracer, or type registrations (AfterConnect). cfg must come
// from pgxpool.ParseConfig, which an empty string satisfies; pgx panics on any
// other. OpenConfig works on a copy, so cfg is never changed and can be used
// again, and liteorm.WithPool overrides the copy's pool settings where its fields
// are non-zero.
func OpenConfig(ctx context.Context, cfg *pgxpool.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	if cfg == nil {
		return nil, errors.New("postgres: OpenConfig needs a configuration, got nil")
	}
	cfg = cfg.Copy()
	if isTextMode(cfg.ConnConfig.DefaultQueryExecMode) && cfg.ConnConfig.DescriptionCacheCapacity <= 0 {
		cfg.ConnConfig.DescriptionCacheCapacity = descriptionCacheSize // for textByType
	}
	c := &conn{cfg: cfg, loc: time.UTC, registered: new(userTypes)}
	liteorm.New(c, sqlgen.Postgres, opts...) // applies WithPool and WithTimestampLocation to c
	applyLocation(cfg, c.loc)
	exactValues(cfg)
	c.registered.hook(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, normalizeError(err)
	}
	d, probeErr := probeDialect(ctx, pool)
	c.open(pool)
	db := liteorm.New(c, d, opts...)
	if probeErr != nil {
		db.Logger().WarnContext(ctx, "postgres: server version probe failed; assuming the server cannot return the old rows of an UPDATE", "err", probeErr)
	}
	return db, nil
}

// returningOldVersion is the first server_version_num whose RETURNING can read
// the row from before the statement.
const returningOldVersion = 180000

// probeDialect picks the dialect for the server q reaches. A failed probe never
// fails Open: the dialect then has what every supported version does, and the
// error is returned with it, for Open to log at warn level.
func probeDialect(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (dialect.Dialect, error) {
	var version int
	if err := q.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		return sqlgen.Postgres, normalizeError(err)
	}
	return sqlgen.PostgresFor(sqlgen.PostgresServer{ReturningOld: version >= returningOldVersion}), nil
}

// pgxQuerier is the statement surface a pool, an acquired connection and a
// transaction share.
type pgxQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// runner runs statements on x and adapts the results to the core contracts,
// resolving or refusing the arguments (internal/invalidarg) and normalizing
// driver errors.
type runner struct {
	x pgxQuerier
	// open is the open results of a pinned connection and the transaction on it, or of a
	// transaction on one from the pool; nil for a pool.
	open  *openrows.Set
	owner any // the transaction of x, for open; nil for a connection
	connInfo
}

// connInfo is what the connections of a pool have in common.
type connInfo struct {
	text  bool       // they are in a text mode of pgx (see textByType)
	types *userTypes // the types registered with them, or nil
}

func (r runner) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := r.open.Check(); err != nil {
		return nil, err
	}
	args, err := invalidarg.Resolve(wallClocks(args), nativeValuer)
	if err != nil {
		return nil, err
	}
	rows, err := r.x.Query(ctx, query, r.queryArgs(args)...)
	if err != nil {
		return nil, withContextError(ctx, normalizeError(err))
	}
	return &rowsAdapter{rows: rows, open: r.open.Add(r.owner, func() error { rows.Close(); return nil })}, nil
}

func (r runner) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := r.open.Check(); err != nil {
		return nil, err
	}
	args, err := invalidarg.Resolve(wallClocks(args), nativeValuer)
	if err != nil {
		return nil, err
	}
	ct, err := r.x.Exec(ctx, query, r.execArgs(args)...)
	if err != nil {
		return nil, withContextError(ctx, normalizeError(err))
	}
	if r.types != nil && len(args) == 0 && mayCreateType(query) {
		r.types.changed(ctx, r.x, r.open != nil)
	}
	return result{ct: ct}, nil
}

// pgxSource is the surface a pool and an acquired connection share: statements,
// transactions, COPY and a ping.
type pgxSource interface {
	pgxQuerier
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
	Ping(ctx context.Context) error
	// withConn calls f with a connection, which f must not keep, and the context to use it with.
	withConn(ctx context.Context, f func(context.Context, *pgx.Conn) error) error
}

// poolSource is a pool as a pgxSource.
type poolSource struct{ *pgxpool.Pool }

func (p poolSource) withConn(ctx context.Context, f func(context.Context, *pgx.Conn) error) error {
	return p.AcquireFunc(ctx, func(c *pgxpool.Conn) error { return f(ctx, c.Conn()) })
}

// source is a runner over a pool or an acquired connection that also begins
// transactions and bulk-inserts with COPY.
type source struct {
	runner
	src pgxSource
}

// newSource makes a source over src, whose open results open counts when src is one connection.
func newSource(src pgxSource, open *openrows.Set, info connInfo) source {
	return source{runner: runner{x: src, open: open, connInfo: info}, src: src}
}

// Ping sends the server an empty statement, satisfying liteorm.Pinger.
func (s source) Ping(ctx context.Context) error {
	return withContextError(ctx, normalizeError(s.src.Ping(ctx)))
}

func (s source) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return s.BeginTx(ctx, liteorm.TxOptions{})
}

// BeginTx begins a transaction that is rolled back when ctx ends (see binding). A context
// that can't end costs nothing.
func (s source) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	o, err := pgTxOpts(opts)
	if err != nil {
		return nil, err
	}
	if err := s.open.Check(); err != nil { // pgx closes a connection on which BEGIN fails
		return nil, err
	}
	tx, err := s.src.BeginTx(ctx, o)
	if err != nil {
		return nil, withContextError(ctx, normalizeError(err))
	}
	if ctx.Done() == nil {
		return newTxAdapter(tx, s.open, s.connInfo), nil
	}
	h, _ := s.src.(*heldConn)
	bound := bind(ctx, tx, h)
	t := newTxAdapter(bound, s.open, s.connInfo)
	bound.b.start(t.open, t.owner)
	return t, nil
}

// CopyFrom is the native bulk-insert fast path (Postgres COPY). The liteorm
// RowSource is shimmed to pgx.CopyFromSource so the driver type never appears in
// liteorm's public API. table is treated as a single unqualified identifier; a
// schema-qualified target is not supported on this path. A row with an invalid
// argument stops the COPY, which then inserts nothing. A column of a type that pgx has no
// binary form for is an error that matches liteorm.ErrUnsupported.
func (s source) CopyFrom(ctx context.Context, table string, columns []string, src liteorm.RowSource) (int64, error) {
	if err := s.open.Check(); err != nil {
		return 0, err
	}
	if err := s.checkCopyTypes(ctx, table, columns); err != nil {
		return 0, withContextError(ctx, normalizeError(err))
	}
	cs := &copySource{src: src, columns: columns}
	n, err := s.src.CopyFrom(ctx, pgx.Identifier{table}, columns, cs)
	if cs.err != nil {
		// The server reports only that the client gave up, quoting the message.
		return 0, cs.err
	}
	return n, withContextError(ctx, normalizeError(err))
}

// conn adapts a native *pgxpool.Pool to liteorm's contracts and capabilities.
// Open makes it over the pool's configuration, sizes that through SizePool, then
// builds the pool and hands it to open.
type conn struct {
	source
	cfg  *pgxpool.Config // the configuration the pool is built from; nil once it is
	loc  *time.Location  // the zone of TIMESTAMP columns; the pool is built with it
	pool *pgxpool.Pool
	// registered are the types that the hooks of cfg register with the connections.
	registered *userTypes
}

// open adopts pool, built from c.cfg.
func (c *conn) open(pool *pgxpool.Pool) {
	info := connInfo{text: isTextMode(c.cfg.ConnConfig.DefaultQueryExecMode), types: c.registered}
	c.source, c.pool, c.cfg = newSource(poolSource{pool}, nil, info), pool, nil
}

// SizePool applies the limits of a liteorm.WithPool option to the configuration
// the pool is built from, satisfying liteorm.PoolSizer: MaxOpen as MaxConns
// (capped at pgx's int32 range), MaxLifetime as MaxConnLifetime and MaxIdleTime
// as MaxConnIdleTime. pgx has no cap on idle connections, so MaxIdle is not
// applied. A zero field leaves that setting as the configuration has it. Once the
// pool is built it has no effect.
func (c *conn) SizePool(limits liteorm.PoolLimits) {
	if c.cfg == nil {
		return
	}
	if limits.MaxOpen > 0 {
		c.cfg.MaxConns = int32(min(limits.MaxOpen, math.MaxInt32))
	}
	if limits.MaxLifetime > 0 {
		c.cfg.MaxConnLifetime = limits.MaxLifetime
	}
	if limits.MaxIdleTime > 0 {
		c.cfg.MaxConnIdleTime = limits.MaxIdleTime
	}
}

// Close closes the pool, waiting for every connection taken from it.
func (c *conn) Close() error { c.pool.Close(); return nil }

// RunOnConn acquires one connection from the pool, runs fn on it, and releases
// it, satisfying liteorm.ConnPinner. The pinned connection keeps the COPY fast
// path, so bulk inserts inside a pinned session use it too. A transaction fn
// left open is rolled back first; a connection still sending rows fn left open
// is closed instead of going back to the pool, and so is one after an error that
// pinned.Discard marked.
func (c *conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) (err error) {
	pc, err := c.pool.Acquire(ctx)
	if err != nil {
		return normalizeError(err)
	}
	h := &heldConn{pc: pc}
	h.gate.init()
	p := &pinnedConn{source: newSource(h, new(openrows.Set), c.connInfo), scope: pinned.NewScope()}
	defer func() {
		left := p.scope.End(ctx)
		h.gate.settle()
		if pinned.Discarded(err) {
			h.close(ctx)
		}
		h.release()
		if err == nil {
			err = left
		}
	}()
	return fn(p)
}

// closeTimeout bounds how long closing one connection may take.
const closeTimeout = 5 * time.Second

// heldConn is an acquired pool connection that can be used after its release: a
// *pgxpool.Conn panics then, a heldConn returns pinned.ErrReleased.
type heldConn struct {
	mu sync.RWMutex // read-held by a call on pc, so release waits for it
	pc *pgxpool.Conn

	gate  gate                    // of the transactions with a binding
	bound atomic.Pointer[binding] // the last of them
}

// enter takes the connection for a call with ctx, and returns the context to make it with.
// While a transaction with a binding is open, the call goes through that, and leaves it when
// it is done; else the binding is nil. h.mu is read-held.
func (h *heldConn) enter(ctx context.Context) (context.Context, *binding, error) {
	if h.pc == nil {
		return nil, nil, pinned.ErrReleased
	}
	b := h.bound.Load()
	if b == nil {
		return ctx, nil, nil
	}
	ctx, through, err := b.enterBeside(ctx)
	if !through {
		b = nil
	}
	return ctx, b, err
}

// close closes the connection, so that release doesn't put it back in the pool.
func (h *heldConn) close(ctx context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	_ = h.pc.Conn().Close(ctx)
}

func (h *heldConn) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pc.Release()
	h.pc = nil
}

func (h *heldConn) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return h.pc.Query(ctx, query, args...)
	}
	defer b.leave()
	return b.opened(h.pc.Query(ctx, query, args...))
}

func (h *heldConn) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if b == nil {
		return h.pc.Exec(ctx, query, args...)
	}
	defer b.leave()
	tag, err := h.pc.Exec(ctx, query, args...)
	return tag, withContextError(b.ctx, err)
}

func (h *heldConn) Ping(ctx context.Context) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return err
	}
	if b == nil {
		return h.pc.Ping(ctx)
	}
	defer b.leave()
	return withContextError(b.ctx, h.pc.Ping(ctx))
}

func (h *heldConn) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return nil, err
	}
	if b != nil {
		defer b.leave()
	}
	return h.pc.BeginTx(ctx, opts)
}

func (h *heldConn) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return 0, err
	}
	if b == nil {
		return h.pc.CopyFrom(ctx, table, columns, src)
	}
	defer b.leave()
	n, err := h.pc.CopyFrom(ctx, table, columns, src)
	return n, withContextError(b.ctx, err)
}

func (h *heldConn) withConn(ctx context.Context, f func(context.Context, *pgx.Conn) error) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	ctx, b, err := h.enter(ctx)
	if err != nil {
		return err
	}
	if b == nil {
		return f(ctx, h.pc.Conn())
	}
	defer b.leave()
	return withContextError(b.ctx, f(ctx, h.pc.Conn()))
}

// pinnedConn adapts one acquired pool connection to the core contracts.
type pinnedConn struct {
	source
	scope *pinned.Scope // the transactions the callback has open
}

func (p *pinnedConn) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return p.BeginTx(ctx, liteorm.TxOptions{})
}

func (p *pinnedConn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	tx, err := p.source.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return p.scope.Tx(ctx, tx)
}

// RunOnConn runs fn on the pinned connection itself.
func (p *pinnedConn) RunOnConn(_ context.Context, fn func(q liteorm.Querier) error) error {
	return fn(p)
}

// Pooled reports whether a pooler such as PgBouncer sits between the connection and the
// server, for pinned.Pooled. The process the server names isn't the one that the login
// named then, since a pooler makes that up. That doesn't tell whether the pooler shares its
// connections by the transaction or by the session, where the connection is as good as a
// direct one: only a recent PgBouncer says it.
func (p *pinnedConn) Pooled(ctx context.Context) (bool, error) {
	h, ok := p.src.(*heldConn)
	if !ok {
		return false, nil
	}
	rows, err := h.Query(ctx, "SELECT pg_backend_pid()")
	if err != nil {
		return false, withContextError(ctx, normalizeError(err))
	}
	pid, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[uint32])
	if err != nil {
		return false, withContextError(ctx, normalizeError(err))
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.pc == nil {
		return false, pinned.ErrReleased
	}
	conn := h.pc.Conn()
	return pid != conn.PgConn().PID() && poolMode(conn) != sessionPooling, nil
}

// sessionPooling is the poolMode in which a client keeps its connection of the server.
const sessionPooling = "session"

// poolMode returns the pool_mode of the PgBouncer that conn goes through, or "" when it
// doesn't say, or there is none.
func poolMode(conn *pgx.Conn) string {
	return conn.PgConn().ParameterStatus("pgbouncer.pool_mode")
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
type rowsAdapter struct {
	rows    pgx.Rows
	open    *openrows.Result // the rows in runner.open
	checked bool             // the columns fit the destinations of the first Scan
	bytea   []int            // the BYTEA columns; set with checked
	docs    []int            // the JSON, JSONB and XML columns; set with checked
	uuid    []int            // the UUID columns that come as text; set with checked
	saves   *savepoint.Stack // the transaction the rows are of, which wants their error
}

func (r *rowsAdapter) Next() bool {
	if r.rows.Next() {
		return true
	}
	r.open.Done()
	return false
}

// Scan scans the current row. A TIMESTAMPTZ column is read as an instant in the
// process's zone, so a destination that takes a wall clock refuses it. A BYTEA
// column is read into a string as its bytes, which pgx refuses, and a UUID into a slice of
// bytes as its 16 bytes in every query mode. JSON and XML go into a string or a slice of
// bytes as their text.
func (r *rowsAdapter) Scan(dest ...any) error {
	if !r.checked {
		for i, fd := range r.rows.FieldDescriptions() {
			if i == len(dest) {
				break
			}
			if _, ok := dest[i].(typedarg.WallClockScanner); ok && fd.DataTypeOID == pgtype.TimestamptzOID {
				return typedarg.ZonedColumnError(fd.Name, "timestamptz")
			}
			switch fd.DataTypeOID {
			case pgtype.ByteaOID:
				r.bytea = append(r.bytea, i)
			case pgtype.JSONOID, pgtype.JSONBOID, pgtype.XMLOID:
				r.docs = append(r.docs, i)
			}
			if fd.DataTypeOID == pgtype.UUIDOID && fd.Format == pgx.TextFormatCode {
				r.uuid = append(r.uuid, i)
			}
		}
		r.checked = true
	}
	if len(r.bytea) > 0 {
		dest = scanDests(dest, r.bytea, isString, func(dst reflect.Value) any { return &rawText{dst} })
	}
	if len(r.docs) > 0 {
		dest = scanDests(dest, r.docs, isDocument, func(dst reflect.Value) any { return &rawText{dst} })
	}
	if len(r.uuid) > 0 {
		dest = scanDests(dest, r.uuid, isBytes, func(dst reflect.Value) any { return &uuidBytes{dst} })
	}
	return r.rows.Scan(dest...)
}
func (r *rowsAdapter) Columns() ([]string, error) {
	fds := r.rows.FieldDescriptions()
	if len(fds) == 0 { // those of a result that was cut off are gone
		if err := r.Err(); err != nil {
			return nil, err
		}
	}
	cols := make([]string, len(fds))
	for i, fd := range fds {
		cols[i] = fd.Name
	}
	return cols, nil
}
func (r *rowsAdapter) Close() error {
	defer r.open.Done()
	r.rows.Close()
	return nil
}
func (r *rowsAdapter) Err() error {
	err := normalizeError(r.rows.Err())
	if r.saves != nil {
		r.saves.Failed(err)
	}
	return cmp.Or(err, r.open.Err())
}

// Values is advanced/best-effort: on pgx-native it may surface pgtype values for
// exotic columns. Prefer Scan.
func (r *rowsAdapter) Values() ([]any, error) { return r.rows.Values() }

// result wraps pgconn.CommandTag as liteorm.Result. It intentionally does NOT
// implement LastInsertIder — Postgres uses RETURNING instead.
type result struct{ ct pgconn.CommandTag }

func (r result) RowsAffected() int64 { return r.ct.RowsAffected() }

// txAdapter wraps pgx.Tx. Nested Begin uses pgx's native savepoint machinery,
// giving the uniform nested-Begin model the core expects. pgx numbers the
// savepoints itself but does not know that ending one ends those set after it;
// saves does, so a statement the server would refuse, aborting the whole
// transaction, is refused before it is sent.
type txAdapter struct {
	runner
	tx    pgx.Tx
	bound *binding         // ties the transaction to the context it began with, or nil
	saves *savepoint.Stack // the transaction's open savepoints
	n     int              // the savepoint's number in saves; 0 for the transaction itself
	ended bool             // Commit or Rollback of the transaction itself has run
}

// newTxAdapter adapts tx. open is the open results of the connection it is on, or nil when
// nobody else has that.
func newTxAdapter(tx pgx.Tx, open *openrows.Set, info connInfo) *txAdapter {
	if open == nil {
		open = new(openrows.Set)
	}
	saves := &savepoint.Stack{}
	t := &txAdapter{runner: runner{x: tx, open: open, owner: saves, connInfo: info}, tx: tx, saves: saves}
	if b, ok := tx.(*boundTx); ok {
		t.bound = b.b
	}
	return t
}

// check returns why t takes no statement, or nil.
func (t *txAdapter) check() error {
	if err := t.saves.Check(t.n); err != nil || t.bound == nil {
		return err
	}
	return normalizeError(t.bound.check())
}

// conn returns the connection t is on.
func (t *txAdapter) conn() *pgx.Conn {
	if t.bound != nil {
		return t.bound.conn
	}
	return t.tx.Conn()
}

func (t *txAdapter) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	rows, err := t.runner.Query(ctx, query, args...)
	t.saves.Failed(err)
	if r, ok := rows.(*rowsAdapter); ok {
		r.saves = t.saves
	}
	return rows, err
}

func (t *txAdapter) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	res, err := t.runner.Exec(ctx, query, args...)
	t.saves.Failed(err)
	return res, err
}

func (t *txAdapter) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	if err := t.open.Check(); err != nil {
		return nil, err
	}
	conn := t.conn()
	inner, err := t.tx.Begin(ctx)
	if err != nil {
		return nil, t.lost(ctx, conn, normalizeError(err))
	}
	n := t.saves.Next()
	t.saves.Push(n)
	return &txAdapter{runner: runner{x: inner, open: t.open, owner: t.owner, connInfo: t.connInfo}, tx: inner, bound: t.bound, saves: t.saves, n: n}, nil
}

// Commit commits the transaction. When ctx has ended, or the context the transaction began
// with, nothing is stored. When one ends once the COMMIT is on its way, the call waits for the
// server's answer all the same: the server would most likely store the work, and the error
// would say that it didn't. So it is with a savepoint, which stays open when it can't be
// released, to be rolled back.
func (t *txAdapter) Commit(ctx context.Context) error {
	if t.n != 0 {
		if err := cmp.Or(t.check(), t.open.Check()); err != nil {
			return err
		}
		if t.aborted() { // the server would refuse, and pgx forget the savepoint
			return t.saves.Aborted(errAborted)
		}
		return t.endSavepoint(ctx, t.tx.Commit)
	}
	sent := false
	err := t.end(ctx, func(ctx context.Context) error {
		if sent = ctx.Err() == nil; sent {
			ctx = context.WithoutCancel(ctx)
		}
		if t.bound == nil {
			return commit(ctx, t.tx)
		}
		return t.tx.Commit(ctx)
	})
	if sent { // the end of ctx since then is not why it failed
		return err
	}
	if err != nil && t.bound != nil && errors.Is(err, liteorm.ErrTransactionLost) {
		if ended := t.bound.ctx.Err(); ended != nil && !errors.Is(err, ended) {
			return fmt.Errorf("%w: %w", ended, err)
		}
	}
	return withContextError(ctx, err)
}

// commit commits tx, a transaction and no savepoint. When the COMMIT was sent and the server
// didn't say what became of it, the error says so.
func commit(ctx context.Context, tx pgx.Tx) error {
	err := tx.Commit(ctx)
	if err == nil || errors.Is(err, pgx.ErrTxClosed) || errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return err
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok && pg.Code != stateResolutionUnknown && pg.Code != stateCompletionUnknown {
		return err
	}
	return fmt.Errorf("%w: %w", liteorm.ErrUnknownResult, err)
}

// Rollback of a savepoint closes the rows that are open first: the server takes no
// statement while it sends them.
func (t *txAdapter) Rollback(ctx context.Context) error {
	if t.n != 0 && t.check() == nil {
		t.open.Close()
		return t.endSavepoint(ctx, t.tx.Rollback)
	}
	return t.end(ctx, t.tx.Rollback)
}

// endSavepoint runs finish, the Commit or Rollback of a savepoint that is open. When ctx has
// ended, the savepoint stays open. pgx, which closes it whether or not it sends the
// statement, doesn't see ctx end after that.
func (t *txAdapter) endSavepoint(ctx context.Context, finish func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return t.end(context.WithoutCancel(ctx), finish)
}

// aborted reports whether a statement of the transaction failed, so that the server refuses
// all but a rollback.
func (t *txAdapter) aborted() bool {
	if t.bound != nil {
		return t.bound.aborted()
	}
	return failedTransaction(t.conn())
}

// errAborted is the error of a Commit of a savepoint in which a statement failed.
var errAborted = errors.New("postgres: a statement in the savepoint failed, so it can only be rolled back")

// end runs finish, the Commit or Rollback of t.tx. pgx closes a savepoint even
// when its statement fails, so the savepoint ends either way. A savepoint that fails to
// end may do so because the transaction is gone, as after a COMMIT in a statement of the
// caller's (see lost).
func (t *txAdapter) end(ctx context.Context, finish func(context.Context) error) error {
	if t.n == 0 {
		if !t.ended && (t.bound == nil || !t.bound.isOver()) { // else the rows are of what came after it on the connection
			t.open.CloseOthers(t.owner) // the server takes no statement while it sends them
		}
		t.ended = true
		defer t.open.Forget(t.owner)
	}
	if err := t.saves.Check(t.n); err != nil {
		if t.n == 0 { // the transaction is lost, but its connection goes back to the pool
			_ = t.tx.Rollback(ctx)
		}
		return err
	}
	conn := t.conn()
	err := normalizeError(finish(ctx))
	if err != nil && t.n != 0 {
		err = t.lost(ctx, conn, err)
	}
	t.saves.End(t.n)
	return err
}

// lost returns err, the error of a statement that sets or ends a savepoint on conn. When
// there is no transaction on conn anymore, or conn is closed, no other statement is sent,
// and the error says so.
func (t *txAdapter) lost(ctx context.Context, conn *pgx.Conn, err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return err // ended through its pgx.Tx, whose connection may be in other use by now
	}
	if t.bound != nil && !t.bound.gone() || t.bound == nil && !noTransaction(conn) {
		return err
	}
	if ended := ctx.Err(); ended != nil && !errors.Is(err, ended) {
		err = fmt.Errorf("%w: %w", ended, err)
	}
	return t.saves.Lose(liteorm.ErrTransactionLost, err)
}

// failedTransaction reports whether the transaction on conn takes a rollback only.
func failedTransaction(conn *pgx.Conn) bool { return conn.PgConn().TxStatus() == 'E' }

// noTransaction reports whether no transaction is open on conn, or conn is closed.
func noTransaction(conn *pgx.Conn) bool {
	return conn.IsClosed() || conn.PgConn().TxStatus() == 'I'
}

// copySource shims a liteorm.RowSource to pgx.CopyFromSource, resolving or
// refusing the values of each row.
type copySource struct {
	src     liteorm.RowSource
	columns []string
	err     error // the error that made Values stop the COPY
}

func (c *copySource) Next() bool { return c.src.Next() }
func (c *copySource) Err() error { return c.src.Err() }
func (c *copySource) Values() ([]any, error) {
	row, err := c.src.Values()
	if err == nil {
		row, err = invalidarg.ResolveRow(c.columns, wallClocks(row), nativeValuer)
	}
	if err != nil {
		c.err = err
		return nil, err
	}
	return row, nil
}

// SQLSTATE codes liteorm classifies.
const (
	stateUniqueViolation     = "23505"
	stateForeignKeyViolation = "23503"
	stateRestrictViolation   = "23001" // a foreign key with RESTRICT, 23503 before Postgres 18
	stateNotNullViolation    = "23502"
	stateCheckViolation      = "23514"
	stateExclusionViolation  = "23P01"
	stateDeadlockDetected    = "40P01"
	stateSerialization       = "40001"
	stateLockNotAvailable    = "55P03" // lock_timeout or NOWAIT
	stateResolutionUnknown   = "08007" // the server lost the one it passed a COMMIT on to
	stateCompletionUnknown   = "40003"
	stateReadOnlyTransaction = "25006" // a read-only transaction or a hot standby
	stateInsufficientPrivs   = "42501"
	stateInvalidPassword     = "28P01"
	stateInvalidAuth         = "28000" // no such role, a role that may not log in, or no pg_hba.conf entry
	stateProtocolViolation   = "08P01" // also what PgBouncer reports for nearly everything it refuses itself
)

// poolerLogins are the messages of PgBouncer for a login that it refuses, which it reports
// with stateProtocolViolation.
var poolerLogins = map[string]bool{
	"SASL authentication failed":        true,
	"password authentication failed":    true,
	"certificate authentication failed": true,
	`"trust" authentication failed`:     true,
	"no such user":                      true,
	"empty password returned by client": true,
	"login rejected":                    true,
	"unix socket login rejected":        true,
}

// sentinelByState maps a SQLSTATE to its liteorm sentinel.
var sentinelByState = map[string]error{
	stateUniqueViolation:     liteorm.ErrUnique,
	stateForeignKeyViolation: liteorm.ErrForeignKey,
	stateRestrictViolation:   liteorm.ErrForeignKey,
	stateNotNullViolation:    liteorm.ErrNotNull,
	stateCheckViolation:      liteorm.ErrCheck,
	stateExclusionViolation:  liteorm.ErrExclusion,
	stateDeadlockDetected:    liteorm.ErrDeadlock,
	stateSerialization:       liteorm.ErrSerialization,
	stateLockNotAvailable:    liteorm.ErrLockTimeout,
	stateReadOnlyTransaction: liteorm.ErrReadOnly,
	stateInsufficientPrivs:   liteorm.ErrPermission,
	stateInvalidPassword:     liteorm.ErrAuthentication,
	stateInvalidAuth:         liteorm.ErrAuthentication,
}

// normalizeError maps pgconn.PgError SQLSTATEs to liteorm sentinels, dual-wrapping
// so both errors.Is (sentinel) and errors.As (driver error) stay reachable. pgx
// already proxies sql.ErrNoRows, so liteorm.ErrNoRows works unchanged; the use
// of a finished transaction is made to match sql.ErrTxDone here.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrTxClosed) {
		return sqlerr.Wrap(sql.ErrTxDone, err)
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		if pg.Code == stateProtocolViolation && poolerLogins[pg.Message] {
			return sqlerr.Wrap(liteorm.ErrAuthentication, err)
		}
		return sqlerr.WithViolation(sqlerr.Classify(sentinelByState, pg.Code, err), violationOf(pg))
	}
	return err
}

// withContextError returns err, the error of a call with ctx, with that of ctx when it has
// ended. pgx closes the connection when a context ends while a statement runs, and says only
// that from then on. What the server answered, and the end of the transaction, stay as they are.
func withContextError(ctx context.Context, err error) error {
	ended := ctx.Err()
	if err == nil || ended == nil || errors.Is(err, ended) || errors.Is(err, sql.ErrTxDone) {
		return err
	}
	if _, ok := errors.AsType[*pgconn.PgError](err); ok {
		return err
	}
	return fmt.Errorf("%w: %w", ended, err)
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
	_ liteorm.Pinger        = (*conn)(nil)
	_ liteorm.Pinger        = (*pinnedConn)(nil)
	_ liteorm.BackendTx     = (*txAdapter)(nil)
	_ liteorm.Rows          = (*rowsAdapter)(nil)
	_ liteorm.Result        = result{}
)
