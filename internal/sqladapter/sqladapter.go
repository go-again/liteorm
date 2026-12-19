// Package sqladapter adapts a database/sql *sql.DB to liteorm's core contracts,
// shared by every database/sql-based backend (SQLite, MySQL, MSSQL). Each backend
// supplies its dialect and an error-normalization function; this package provides
// the Querier/Rows/Result/Beginner/Tx adapters and savepoint-based nested
// transactions. (The native-pgx Postgres backend does NOT use this — it wraps
// pgx directly.)
package sqladapter

import (
	"context"
	"database/sql"
	"fmt"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// NormalizeFunc maps a driver error to a liteorm sentinel (or returns it as-is).
type NormalizeFunc func(error) error

// Open wraps db as a liteorm.DB on dialect d, normalizing driver errors via norm.
func Open(db *sql.DB, d dialect.Dialect, norm NormalizeFunc, opts ...liteorm.Option) *liteorm.DB {
	return OpenChecked(db, d, norm, nil, opts...)
}

// TxCheck vets the options of a transaction before it begins. An error it
// returns is returned from BeginTx as is, and no transaction begins.
type TxCheck func(liteorm.TxOptions) error

// OpenChecked is Open with check run before every transaction begins, on the
// returned handle and on any connection pinned from it. A backend uses it to
// refuse options its driver accepts but does not honour. A nil check accepts
// every option.
func OpenChecked(db *sql.DB, d dialect.Dialect, norm NormalizeFunc, check TxCheck, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(&conn{db: db, d: d, norm: norm, check: check}, d, opts...)
}

// RawDB returns the underlying *sql.DB of a sqladapter-backed session (e.g. a
// remote quicSQL handle from dialect/sqlite.WrapDB), so a backend can reach a
// driver-specific capability via sql.Conn.Raw. It returns false for any other
// Querier (e.g. the native gosqlite-backed local conn).
func RawDB(q liteorm.Querier) (*sql.DB, bool) {
	c, ok := q.(*conn)
	if !ok {
		return nil, false
	}
	return c.db, true
}

// TxBeginner is implemented by both *sql.DB and a pinned *sql.Conn.
type TxBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// WrapRows adapts a *sql.Rows to liteorm.Rows, normalizing Err via norm. Backends
// that wrap a driver other than plain *sql.DB (e.g. the gosqlite-backed SQLite
// adapter) reuse this instead of reimplementing the row adapter.
func WrapRows(rows *sql.Rows, norm NormalizeFunc) liteorm.Rows {
	if norm == nil {
		norm = func(e error) error { return e }
	}
	return &rowsAdapter{rows: rows, norm: norm}
}

// WrapResult adapts a sql.Result to liteorm.Result (also a LastInsertIder).
func WrapResult(res sql.Result) liteorm.Result { return resultAdapter{res: res} }

// BeginTx starts a transaction on src (a *sql.DB or a pinned *sql.Conn) and
// adapts it to liteorm.Tx with savepoint-based nested transactions.
func BeginTx(ctx context.Context, src TxBeginner, d dialect.Dialect, norm NormalizeFunc, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if norm == nil {
		norm = func(e error) error { return e }
	}
	o, err := txOpts(d, opts)
	if err != nil {
		return nil, err
	}
	tx, err := src.BeginTx(ctx, o)
	if err != nil {
		return nil, norm(err)
	}
	return &txAdapter{txQuerier: txQuerier{tx: tx, d: d, norm: norm}}, nil
}

type conn struct {
	db    *sql.DB
	d     dialect.Dialect
	norm  NormalizeFunc
	check TxCheck // nil: every option is accepted
}

func (c *conn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := c.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, c.norm(err)
	}
	return &rowsAdapter{rows: rows, norm: c.norm}, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	res, err := c.db.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, c.norm(err)
	}
	return resultAdapter{res: res}, nil
}

func (c *conn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return c.BeginTx(ctx, liteorm.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if c.check != nil {
		if err := c.check(opts); err != nil {
			return nil, err
		}
	}
	return BeginTx(ctx, c.db, c.d, c.norm, opts)
}

func (c *conn) Close() error { return c.db.Close() }

// RunOnConn takes one connection from the pool, runs fn on it, and returns it
// to the pool, satisfying liteorm.ConnPinner.
func (c *conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) error {
	sc, err := c.db.Conn(ctx)
	if err != nil {
		return c.norm(err)
	}
	defer func() { _ = sc.Close() }()
	return fn(&pinnedConn{sc: sc, d: c.d, norm: c.norm, check: c.check})
}

// pinnedConn adapts one *sql.Conn taken from the pool to the core contracts.
type pinnedConn struct {
	sc    *sql.Conn
	d     dialect.Dialect
	norm  NormalizeFunc
	check TxCheck // the pool's check; nil accepts every option
}

func (p *pinnedConn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := p.sc.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, p.norm(err)
	}
	return &rowsAdapter{rows: rows, norm: p.norm}, nil
}

func (p *pinnedConn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	res, err := p.sc.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, p.norm(err)
	}
	return resultAdapter{res: res}, nil
}

func (p *pinnedConn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return p.BeginTx(ctx, liteorm.TxOptions{})
}

func (p *pinnedConn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if p.check != nil {
		if err := p.check(opts); err != nil {
			return nil, err
		}
	}
	return BeginTx(ctx, p.sc, p.d, p.norm, opts)
}

// RunOnConn runs fn on the pinned connection itself.
func (p *pinnedConn) RunOnConn(_ context.Context, fn func(q liteorm.Querier) error) error {
	return fn(p)
}

// Stats reports the database/sql connection-pool statistics, satisfying
// liteorm.StatsProvider (so every sql-backed dialect — MySQL, SQL Server — exposes
// pool health to schema browsers and admin tooling).
func (c *conn) Stats() liteorm.PoolStats {
	s := c.db.Stats()
	return liteorm.PoolStats{
		MaxOpenConnections: s.MaxOpenConnections,
		OpenConnections:    s.OpenConnections,
		InUse:              s.InUse,
		Idle:               s.Idle,
		WaitCount:          s.WaitCount,
		WaitDuration:       s.WaitDuration,
		MaxIdleClosed:      s.MaxIdleClosed,
		MaxIdleTimeClosed:  s.MaxIdleTimeClosed,
		MaxLifetimeClosed:  s.MaxLifetimeClosed,
	}
}

// txOpts maps o to database/sql options. An unknown isolation level is an
// error, and so is LevelSnapshot on a dialect without
// dialect.FeatSnapshotIsolation, and Deferrable: no database/sql backend has
// deferrable transactions.
func txOpts(d dialect.Dialect, o liteorm.TxOptions) (*sql.TxOptions, error) {
	var lvl sql.IsolationLevel
	switch o.IsoLevel {
	case "":
		lvl = sql.LevelDefault
	case liteorm.LevelSerializable:
		lvl = sql.LevelSerializable
	case liteorm.LevelRepeatableRead:
		lvl = sql.LevelRepeatableRead
	case liteorm.LevelReadCommitted:
		lvl = sql.LevelReadCommitted
	case liteorm.LevelReadUncommitted:
		lvl = sql.LevelReadUncommitted
	case liteorm.LevelSnapshot:
		if !d.Features().Has(dialect.FeatSnapshotIsolation) {
			return nil, fmt.Errorf("liteorm: snapshot isolation is not supported on %s", d.Name())
		}
		lvl = sql.LevelSnapshot
	default:
		return nil, fmt.Errorf("liteorm: unknown isolation level %q", o.IsoLevel)
	}
	if o.Deferrable {
		return nil, fmt.Errorf("liteorm: deferrable transactions are not supported on %s", d.Name())
	}
	return &sql.TxOptions{Isolation: lvl, ReadOnly: o.ReadOnly}, nil
}

type rowsAdapter struct {
	rows *sql.Rows
	norm NormalizeFunc
}

func (r *rowsAdapter) Next() bool                 { return r.rows.Next() }
func (r *rowsAdapter) Scan(dest ...any) error     { return r.rows.Scan(dest...) }
func (r *rowsAdapter) Columns() ([]string, error) { return r.rows.Columns() }
func (r *rowsAdapter) Close() error               { return r.rows.Close() }
func (r *rowsAdapter) Err() error                 { return r.norm(r.rows.Err()) }

func (r *rowsAdapter) Values() ([]any, error) {
	cols, err := r.rows.Columns()
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := r.rows.Scan(ptrs...); err != nil {
		return nil, err
	}
	return vals, nil
}

type resultAdapter struct{ res sql.Result }

func (r resultAdapter) RowsAffected() int64 {
	n, _ := r.res.RowsAffected()
	return n
}

// LastInsertId is exposed unconditionally, so resultAdapter advertises
// liteorm.LastInsertIder for every database/sql backend — including SQL Server,
// whose driver returns an error from it (an inserted key comes back through
// OUTPUT instead). Callers must gate on the dialect's FeatLastInsertID before
// using it (see query.Repo's insert path); the capability assertion alone is
// not a promise the value is meaningful.
func (r resultAdapter) LastInsertId() (int64, error) { return r.res.LastInsertId() }

type txQuerier struct {
	tx   *sql.Tx
	d    dialect.Dialect
	norm NormalizeFunc
}

func (t txQuerier) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, t.norm(err)
	}
	return &rowsAdapter{rows: rows, norm: t.norm}, nil
}

func (t txQuerier) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	res, err := t.tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, t.norm(err)
	}
	return resultAdapter{res: res}, nil
}

type txAdapter struct {
	txQuerier
	depth int
}

func (t *txAdapter) Begin(ctx context.Context) (liteorm.Tx, error) {
	return beginSavepoint(ctx, t.txQuerier, t.depth)
}
func (t *txAdapter) Commit(context.Context) error   { return t.norm(t.tx.Commit()) }
func (t *txAdapter) Rollback(context.Context) error { return t.norm(t.tx.Rollback()) }

type savepoint struct {
	txQuerier
	depth int
	name  string
}

func (s *savepoint) Begin(ctx context.Context) (liteorm.Tx, error) {
	return beginSavepoint(ctx, s.txQuerier, s.depth)
}
func (s *savepoint) Commit(ctx context.Context) error {
	// Releasing a savepoint keeps its changes pending in the outer tx. A dialect
	// with no release statement (T-SQL: the SAVE TRANSACTION marker just
	// persists) makes it a no-op.
	if rel := releaseSavepointSQL(s.d, s.name); rel != "" {
		if _, err := s.tx.ExecContext(ctx, rel); err != nil {
			return s.norm(err)
		}
	}
	return nil
}
func (s *savepoint) Rollback(ctx context.Context) error {
	if _, err := s.tx.ExecContext(ctx, rollbackToSavepointSQL(s.d, s.name)); err != nil {
		return s.norm(err)
	}
	if rel := releaseSavepointSQL(s.d, s.name); rel != "" {
		if _, err := s.tx.ExecContext(ctx, rel); err != nil {
			return s.norm(err)
		}
	}
	return nil
}

func beginSavepoint(ctx context.Context, q txQuerier, depth int) (liteorm.Tx, error) {
	name := fmt.Sprintf("liteorm_sp_%d", depth+1)
	if _, err := q.tx.ExecContext(ctx, saveSavepointSQL(q.d, name)); err != nil {
		return nil, q.norm(err)
	}
	return &savepoint{txQuerier: q, depth: depth + 1, name: name}, nil
}

// Savepoint statements: the dialect's own ([dialect.Savepointer], e.g. T-SQL's
// SAVE/ROLLBACK TRANSACTION with no release), else the standard ones.
func saveSavepointSQL(d dialect.Dialect, name string) string {
	if s, ok := d.(dialect.Savepointer); ok {
		return s.SavepointSQL(name)
	}
	return "SAVEPOINT " + name
}
func rollbackToSavepointSQL(d dialect.Dialect, name string) string {
	if s, ok := d.(dialect.Savepointer); ok {
		return s.RollbackToSavepointSQL(name)
	}
	return "ROLLBACK TO SAVEPOINT " + name
}
func releaseSavepointSQL(d dialect.Dialect, name string) string {
	if s, ok := d.(dialect.Savepointer); ok {
		return s.ReleaseSavepointSQL(name)
	}
	return "RELEASE SAVEPOINT " + name
}

// Compile-time checks.
var (
	_ liteorm.Querier        = (*conn)(nil)
	_ liteorm.Beginner       = (*conn)(nil)
	_ liteorm.ConnPinner     = (*conn)(nil)
	_ liteorm.Querier        = (*pinnedConn)(nil)
	_ liteorm.Beginner       = (*pinnedConn)(nil)
	_ liteorm.ConnPinner     = (*pinnedConn)(nil)
	_ liteorm.Tx             = (*txAdapter)(nil)
	_ liteorm.Tx             = (*savepoint)(nil)
	_ liteorm.Rows           = (*rowsAdapter)(nil)
	_ liteorm.Result         = resultAdapter{}
	_ liteorm.LastInsertIder = resultAdapter{}
)
