// Package sqladapter adapts database/sql to liteorm's core contracts, shared by
// every database/sql-based backend (SQLite, MySQL, SQL Server). Each backend
// supplies a Config — its dialect, an error-normalization function and, where it
// needs them, transaction hooks; this package provides the adapters for a pool
// (Pool), a pinned connection (Conn), rows, results and transactions with
// savepoint-based nesting. (The native-pgx Postgres backend does NOT use this —
// it wraps pgx directly.)
package sqladapter

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/invalidarg"
	"liteorm.org/internal/openrows"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/savepoint"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// NormalizeFunc maps a driver error to a liteorm sentinel (or returns it as-is).
type NormalizeFunc func(error) error

// TxCheck vets the options of a transaction before it begins. An error it
// returns is returned from BeginTx as is, and no transaction begins.
type TxCheck func(liteorm.TxOptions) error

// BeginFunc begins a transaction on src, a *sql.DB or a pinned *sql.Conn, in
// place of BeginTx. A backend uses it for transactions that need more than
// database/sql's options, such as connection state held for the transaction.
type BeginFunc func(ctx context.Context, src TxBeginner, opts liteorm.TxOptions) (liteorm.BackendTx, error)

// Config is how an adapter talks to its backend: the dialect, how driver errors
// are normalized, and how transactions begin.
type Config struct {
	Dialect   dialect.Dialect
	Normalize NormalizeFunc // nil: driver errors are returned as they are
	// Check runs before every transaction begins, on the pool and on any
	// connection pinned from it. A backend uses it to refuse options its driver
	// accepts but does not honor. Nil accepts every option.
	Check TxCheck
	Begin BeginFunc // nil: BeginTx
	// Args, when set, rewrites the arguments of every statement run on the
	// pool, a pinned connection or a transaction before the driver sees them;
	// a backend uses it to bind a Go type the way its column types need. A
	// driver.Valuer has been replaced by its value by then (see Native). It must
	// not modify the slice it is given.
	Args func(args []any) []any
	// ArgsFor, when set, rewrites the arguments Args returned, given the
	// statement they are for; a backend uses it where the way to bind a value
	// depends on its place in the statement. Like Args, it must not modify the
	// slice.
	ArgsFor func(query string, args []any) []any
	// Refuse, when set, returns an error for a statement that can't do outside a transaction
	// what it says, on src, a *sql.DB or a *sql.Conn. The statement is not sent then.
	Refuse func(ctx context.Context, src any, query string) error
	// HoldsTime, when set, reports whether a column of the database gives t back as it is
	// written. An argument it reports false for is refused with
	// liteorm.ErrInvalidArgument. mark has the marks of the argument, and t is its wall
	// clock where it is marked as one.
	HoldsTime func(t time.Time, mark typedarg.Arg) bool
	// HoldsText, when set, reports whether the database gets text as it is. A string it
	// reports false for is refused with liteorm.ErrInvalidArgument.
	HoldsText func(text string) bool
	// ReadTime, when set, returns the function that converts each time.Time read
	// from a column of a database type, named as sql.ColumnType.DatabaseTypeName
	// does, or nil to read the driver's value. It is asked once per column of a
	// result.
	ReadTime func(databaseType string) func(time.Time) time.Time
	// TextTime, when set, returns the time a text holds, for a driver that returns a time
	// as text where the database doesn't tell that it is one. It is asked when a text is
	// to be read into a time.Time. wallClock says that the destination puts the date and
	// time of day in a zone itself (typedarg.WallClockScanner).
	TextTime func(text string, wallClock bool) (time.Time, bool)
	// ReadText, when set, returns the function that gives the text of each []byte
	// read from a column of a database type, named as for ReadTime, or nil to read
	// the driver's value. A string and a sql.Scanner get the text, and a []byte and
	// an any the driver's bytes. It is asked once per column of a result.
	ReadText func(databaseType string) func([]byte) string
	// KeepBytes, when set, reports whether a sql.Scanner, given as the type its values
	// have, gets the driver's bytes in spite of ReadText.
	KeepBytes func(scanner reflect.Type) bool
	// Native, when set, reports whether the driver binds a driver.Valuer by its
	// Go type rather than by its Value alone, such as a type it declares a
	// parameter type for. The driver gets such an argument as it is; any other
	// Valuer reaches it as the value it yields.
	Native func(driver.Valuer) bool
	// Volatile, when set, reports whether the database of sc may be gone once sc is closed,
	// as one that lives in the memory of its connections. Such a connection stays in the
	// pool when it would be discarded (see pinned.Discard).
	Volatile func(ctx context.Context, sc *sql.Conn) bool
	// ResetIsolation, when set, is the statement that returns a connection to
	// the backend's default isolation level. A backend whose connections keep a
	// transaction's level after it ends sets it; it runs on the connection
	// after every transaction begun with another level than IsoDefault, before
	// any other statement can use the connection.
	ResetIsolation string
	// Ended reports whether the database has ended the transaction of tx itself, or its
	// connection is closed, which database/sql doesn't notice. It is asked when a statement
	// that sets or ends a savepoint has failed, with a context that has not ended, and must
	// leave a transaction that is there as it is. Nil never asks.
	Ended func(ctx context.Context, tx *sql.Tx) bool
	// Unanswered, when set, reports whether err, of a statement in a transaction, is not the
	// database's answer to it, so the way to the database failed or was cut short. Ended is
	// asked before the next use of the transaction, and nothing is sent when it reports true.
	Unanswered func(err error) bool
	// Answered, when set, reports whether err, of a COMMIT, is the database's answer to it. Any
	// other error matches liteorm.ErrUnknownResult, but for driver.ErrBadConn, which says that
	// nothing was sent. Nil takes every error for an answer, as those of a database in this
	// process are.
	Answered func(err error) bool
	// OneResult says that a connection can't run a statement while the rows of another one
	// are open. In a transaction and on a pinned connection such a statement is an error
	// then, where the driver would break the connection or wait for itself.
	OneResult bool
	// Rounds, when set, reports whether a query without arguments loses digits of a column
	// of a database type, named as for ReadTime, where the same query prepared doesn't. A
	// query with such a column is prepared then.
	Rounds func(databaseType string) bool

	exact *exactReads   // made by NewPool where Rounds is set
	open  *openrows.Set // those of the connection that a transaction begins on, when it is pinned
}

func (c Config) normalize() NormalizeFunc {
	if c.Normalize == nil {
		return func(e error) error { return e }
	}
	return c.Normalize
}

// Open wraps db as a liteorm.DB on dialect d, normalizing driver errors via norm.
// A backend that needs transaction hooks passes a NewPool to liteorm.New
// instead.
func Open(db *sql.DB, d dialect.Dialect, norm NormalizeFunc, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(NewPool(db, Config{Dialect: d, Normalize: norm}), d, opts...)
}

// RawDB returns the underlying *sql.DB of a session Querier that is a *Pool
// (made by Open or NewPool, e.g. a remote quicSQL handle from
// dialect/sqlite.WrapDB), so a backend can reach a driver-specific capability
// via sql.Conn.Raw. It returns false for any other Querier, including a backend
// type that embeds a *Pool (e.g. the native gosqlite-backed local conn).
func RawDB(q liteorm.Querier) (*sql.DB, bool) {
	p, ok := q.(*Pool)
	if !ok {
		return nil, false
	}
	return p.db, true
}

// TxBeginner is implemented by both *sql.DB and a pinned *sql.Conn.
type TxBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// BeginTx starts a transaction on src (a *sql.DB or a pinned *sql.Conn) and
// adapts it to liteorm.BackendTx with savepoint-based nested transactions. Its
// statements normalize errors and rewrite arguments as cfg says; cfg.Check and
// cfg.Begin are not consulted, so a Config.Begin function can call it.
func BeginTx(ctx context.Context, src TxBeginner, cfg Config, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	norm := cfg.normalize()
	o, err := txOpts(cfg.Dialect, opts)
	if err != nil {
		return nil, err
	}
	if cfg.ResetIsolation != "" && (opts.IsoLevel != liteorm.IsoDefault || ctx.Done() != nil) {
		return beginIsolated(ctx, src, cfg, o)
	}
	if ctx.Done() != nil {
		return beginOwn(ctx, src, &isolatedTx{cfg: cfg}, o)
	}
	tx, err := src.BeginTx(ctx, o)
	if err != nil {
		return nil, norm(err)
	}
	return newTxAdapter(tx, cfg), nil
}

// sqlQuerier is the statement surface *sql.DB, *sql.Conn and *sql.Tx share.
type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// runner runs statements on x and adapts the results to the core contracts,
// normalizing driver errors. It resolves or refuses the arguments as
// internal/invalidarg does, then rewrites them through args when set.
type runner struct {
	x         sqlQuerier
	norm      NormalizeFunc
	refuse    func(context.Context, any, string) error // Config.Refuse; nil in a transaction
	args      func([]any) []any
	argsFor   func(string, []any) []any
	native    func(driver.Valuer) bool
	holds     func(time.Time, typedarg.Arg) bool
	holdsText func(string) bool
	readTime  func(string) func(time.Time) time.Time
	textTime  func(string, bool) (time.Time, bool)
	readText  func(string) func([]byte) string
	keepBytes func(reflect.Type) bool
	feats     dialect.Feature
	exact     *exactReads     // Config.exact
	open      *openrows.Set   // the open results of the connection x, when OneResult is set
	owner     any             // the transaction x, for open; nil for a connection
	begun     context.Context // of an isolatedTx: the context the caller began it with
}

func newRunner(x sqlQuerier, cfg Config) runner {
	r := runner{x: x, norm: cfg.normalize(), args: cfg.Args, argsFor: cfg.ArgsFor, native: cfg.Native, holds: cfg.HoldsTime, holdsText: cfg.HoldsText, readTime: cfg.ReadTime, textTime: cfg.TextTime, readText: cfg.ReadText, keepBytes: cfg.KeepBytes, feats: cfg.Dialect.Features(), exact: cfg.exact}
	if _, pool := x.(*sql.DB); !pool && cfg.OneResult {
		if r.open = cfg.open; r.open == nil {
			r.open = new(openrows.Set)
		}
	}
	if _, tx := x.(*sql.Tx); !tx {
		r.refuse = cfg.Refuse
	}
	return r
}

// Refused returns the error of Config.Refuse for query, which isn't sent, so that package
// migrate can tell before a step begins that a statement of it won't run.
func (r runner) Refused(ctx context.Context, query string) error {
	if r.refuse == nil {
		return nil
	}
	return r.refuse(ctx, r.x, query)
}

func (r runner) bind(ctx context.Context, query string, args []any) ([]any, error) {
	if err := r.Refused(ctx, query); err != nil {
		return nil, err
	}
	args, err := invalidarg.Resolve(args, r.native)
	if err != nil || len(args) == 0 {
		return args, err
	}
	if r.holds != nil {
		if err := refuseTimes(args, r.holds); err != nil {
			return nil, err
		}
	}
	if r.holdsText != nil {
		if err := refuseText(args, r.holdsText); err != nil {
			return nil, err
		}
	}
	if r.args != nil {
		args = r.args(args)
	}
	if r.argsFor != nil {
		args = r.argsFor(query, args)
	}
	return args, nil
}

// failed returns the error of a statement under ctx. A driver may close the connection when
// ctx ends and report that, if it sees it first; the error is the one of ctx then too.
func (r runner) failed(ctx context.Context, err error) error {
	err = cause(ctx, r.begun, r.norm(err))
	if ended := ctx.Err(); ended != nil && (errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone)) {
		return fmt.Errorf("%w: %w", ended, err)
	}
	return err
}

// cause returns err, or the error of begun, the context the transaction began with, when that
// one has ended it: database/sql sees only the transaction's own context, which is canceled
// then, also where the caller's has passed its deadline. ctx is the context of the statement.
func cause(ctx, begun context.Context, err error) error {
	if begun != nil && errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		return cmp.Or(begun.Err(), err)
	}
	return err
}

// normRows returns the function that normalizes the errors of rows read under ctx.
func (r runner) normRows(ctx context.Context) NormalizeFunc {
	if r.begun == nil {
		return r.norm
	}
	begun, norm := r.begun, r.norm
	return func(err error) error { return cause(ctx, begun, norm(err)) }
}

func (r runner) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := r.open.Check(); err != nil {
		return nil, err
	}
	args, err := r.bind(ctx, query, args)
	if err != nil {
		return nil, err
	}
	rows, stmt, err := r.exact.query(ctx, r.x, query, args)
	if err != nil {
		return nil, r.failed(ctx, err)
	}
	out := &rowsAdapter{rows: rows, stmt: stmt, norm: r.normRows(ctx), readTime: r.readTime, textTime: r.textTime, readText: r.readText, keepBytes: r.keepBytes}
	out.open = r.open.Add(r.owner, out.closeRows)
	return out, nil
}

func (r runner) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := r.open.Check(); err != nil {
		return nil, err
	}
	args, err := r.bind(ctx, query, args)
	if err != nil {
		return nil, err
	}
	res, err := r.x.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, r.failed(ctx, err)
	}
	if sqlgen.Blank(query, r.feats) {
		res = driver.RowsAffected(0) // a driver may have no result for no statement, and then res panics
	}
	return resultAdapter{res: res}, nil
}

// beginner is a runner over a source that also begins transactions.
type beginner struct {
	runner
	src sqlBeginner
	cfg Config
}

// sqlBeginner is the surface *sql.DB and *sql.Conn share.
type sqlBeginner interface {
	sqlQuerier
	TxBeginner
}

func newBeginner(src sqlBeginner, cfg Config) beginner {
	cfg.Normalize = cfg.normalize()
	r := newRunner(src, cfg)
	cfg.open = r.open // the transactions on a connection share it
	return beginner{runner: r, src: src, cfg: cfg}
}

// Ping runs SELECT 1, satisfying liteorm.Pinger. PingContext is no substitute: it
// sends nothing when the driver has no Ping of its own.
func (b beginner) Ping(ctx context.Context) error {
	rows, err := b.x.QueryContext(ctx, "SELECT 1")
	if err != nil {
		return b.norm(err)
	}
	defer func() { _ = rows.Close() }()
	rows.Next()
	return b.norm(rows.Err())
}

func (b beginner) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return b.BeginTx(ctx, liteorm.TxOptions{})
}

func (b beginner) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	if b.cfg.Check != nil {
		if err := b.cfg.Check(opts); err != nil {
			return nil, err
		}
	}
	if b.cfg.Begin != nil {
		return b.cfg.Begin(ctx, b.src, opts)
	}
	return BeginTx(ctx, b.src, b.cfg, opts)
}

// Pool adapts a *sql.DB connection pool to the core contracts and the
// ConnPinner, StatsProvider, PoolSizer and Pinger capabilities. A backend that holds more than the
// *sql.DB (a driver handle, its own Close) embeds it.
type Pool struct {
	beginner
	db *sql.DB
}

// NewPool adapts db under cfg.
func NewPool(db *sql.DB, cfg Config) *Pool {
	if cfg.Rounds != nil {
		cfg.exact = &exactReads{rounds: cfg.Rounds, feats: cfg.Dialect.Features()}
	}
	return &Pool{beginner: newBeginner(db, cfg), db: db}
}

// Close closes the pool.
func (p *Pool) Close() error { return p.db.Close() }

// RunOnConn takes one connection from the pool, runs fn on a Conn over it, and
// returns it to the pool, satisfying liteorm.ConnPinner. The Conn carries the
// pool's Config. Rows and transactions fn left open are ended first, because
// sql.Conn.Close waits for them. After an error that pinned.Discard marked the
// connection is closed instead.
func (p *Pool) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) error {
	sc, err := p.db.Conn(ctx)
	if err != nil {
		return p.norm(err)
	}
	defer func() { _ = sc.Close() }()
	err = NewConn(sc, p.cfg).RunOnConn(ctx, fn)
	if !pinned.Discarded(err) {
		return err
	}
	if p.cfg.Volatile != nil && p.cfg.Volatile(ctx, sc) {
		return fmt.Errorf("%w; the connection is kept, with the settings that were made on it, because closing it can lose the in-memory database", err)
	}
	_ = sc.Raw(func(any) error { return driver.ErrBadConn }) // database/sql then closes it
	return err
}

// Stats reports the database/sql connection-pool statistics, satisfying
// liteorm.StatsProvider (so every sql-backed dialect exposes pool health to
// schema browsers and admin tooling).
func (p *Pool) Stats() liteorm.PoolStats {
	s := p.db.Stats()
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

// SizePool applies the limits of a liteorm.WithPool option to the *sql.DB,
// satisfying liteorm.PoolSizer. A zero field leaves that setting as it is.
func (p *Pool) SizePool(limits liteorm.PoolLimits) {
	if limits.MaxOpen > 0 {
		p.db.SetMaxOpenConns(limits.MaxOpen)
	}
	if limits.MaxIdle > 0 {
		p.db.SetMaxIdleConns(limits.MaxIdle)
	}
	if limits.MaxLifetime > 0 {
		p.db.SetConnMaxLifetime(limits.MaxLifetime)
	}
	if limits.MaxIdleTime > 0 {
		p.db.SetConnMaxIdleTime(limits.MaxIdleTime)
	}
}

// Conn adapts one *sql.Conn taken from a pool to the core contracts. It has no
// Close: the connection belongs to whoever took it from the pool.
type Conn struct {
	beginner
	scope *pinned.Scope // what a RunOnConn callback has open; nil for a Conn from NewConn
}

// NewConn adapts sc under cfg. The Conn tracks nothing it has open: before sc is
// closed, its user ends that work, or runs it through RunOnConn.
func NewConn(sc *sql.Conn, cfg Config) *Conn {
	return &Conn{beginner: newBeginner(sc, cfg)}
}

func (c *Conn) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := c.scope.Check(); err != nil {
		return nil, err
	}
	rows, err := c.beginner.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return c.scope.Rows(rows)
}

func (c *Conn) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := c.scope.Check(); err != nil {
		return nil, err
	}
	return c.beginner.Exec(ctx, query, args...)
}

func (c *Conn) Ping(ctx context.Context) error {
	if err := c.scope.Check(); err != nil {
		return err
	}
	return c.beginner.Ping(ctx)
}

func (c *Conn) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return c.BeginTx(ctx, liteorm.TxOptions{})
}

func (c *Conn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	if err := cmp.Or(c.scope.Check(), c.open.Check()); err != nil {
		return nil, err
	}
	tx, err := c.beginner.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return c.scope.Tx(ctx, tx)
}

// RunOnConn runs fn on the pinned connection itself, through a Conn that is
// released when fn returns: the rows and transactions fn left open are ended,
// and the connection stays with its owner. Within another RunOnConn callback fn
// runs on c, and the outer call ends what it left open.
func (c *Conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) (err error) {
	if c.scope != nil {
		return fn(c)
	}
	run := &Conn{beginner: c.beginner, scope: pinned.NewScope()}
	defer func() {
		if left := run.scope.End(ctx); err == nil {
			err = left
		}
	}()
	return fn(run)
}

// txOpts maps o to database/sql options. An unknown isolation level is an
// error, and so is IsoSnapshot on a dialect without
// dialect.FeatSnapshotIsolation, and Deferrable: no database/sql backend has
// deferrable transactions.
func txOpts(d dialect.Dialect, o liteorm.TxOptions) (*sql.TxOptions, error) {
	var lvl sql.IsolationLevel
	switch o.IsoLevel {
	case liteorm.IsoDefault:
		lvl = sql.LevelDefault
	case liteorm.IsoSerializable:
		lvl = sql.LevelSerializable
	case liteorm.IsoRepeatableRead:
		lvl = sql.LevelRepeatableRead
	case liteorm.IsoReadCommitted:
		lvl = sql.LevelReadCommitted
	case liteorm.IsoReadUncommitted:
		lvl = sql.LevelReadUncommitted
	case liteorm.IsoSnapshot:
		if !d.Features().Has(dialect.FeatSnapshotIsolation) {
			return nil, unsupported.Mark(fmt.Errorf("liteorm: snapshot isolation is not supported on %s", d.Name()))
		}
		lvl = sql.LevelSnapshot
	default:
		return nil, fmt.Errorf("liteorm: unknown isolation level %q", o.IsoLevel)
	}
	if o.Deferrable {
		return nil, unsupported.Mark(fmt.Errorf("liteorm: deferrable transactions are not supported on %s", d.Name()))
	}
	return &sql.TxOptions{Isolation: lvl, ReadOnly: o.ReadOnly}, nil
}

type rowsAdapter struct {
	rows      *sql.Rows
	stmt      *sql.Stmt        // the statement of rows, when exactReads prepared it
	saves     *savepoint.Stack // the transaction the rows are of, which wants their error
	ctx       context.Context  // the context of the query, in a transaction
	norm      NormalizeFunc
	readTime  func(string) func(time.Time) time.Time // Config.ReadTime
	readText  func(string) func([]byte) string       // Config.ReadText
	keepBytes func(reflect.Type) bool                // Config.KeepBytes
	reads     columnReads                            // what readTime and readText returned for these rows
	open      *openrows.Result                       // the rows in runner.open
	guards    scanGuards

	textTime  func(string, bool) (time.Time, bool) // Config.TextTime
	textTimes bool                                 // these rows have a time in text
}

func (r *rowsAdapter) Next() bool {
	if r.rows.Next() {
		return true
	}
	if r.stmt != nil {
		_ = r.closeRows()
	}
	r.open.Done()
	return false
}

// closeRows closes the rows and then their statement: a driver may not close one whose rows
// it still reads.
func (r *rowsAdapter) closeRows() error {
	err := r.rows.Close()
	if r.stmt != nil {
		_ = r.stmt.Close()
	}
	return err
}

func (r *rowsAdapter) Columns() ([]string, error) {
	cols, err := r.rows.Columns()
	return cols, r.closed(err)
}

func (r *rowsAdapter) Close() error {
	defer r.open.Done()
	if r.saves != nil {
		r.saves.Failed(r.ctx.Err()) // a driver may close the connection for it, also once it has sent the rows
	}
	return r.closeRows()
}

func (r *rowsAdapter) Err() error {
	err := r.norm(r.rows.Err())
	if r.saves != nil {
		r.saves.Failed(err)
	}
	return cmp.Or(err, r.open.Err())
}

func (r *rowsAdapter) Values() ([]any, error) {
	cols, err := r.Columns()
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := r.Scan(ptrs...); err != nil {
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

// txQuerier runs statements in tx, on behalf of the transaction itself or of
// one of its savepoints.
type txQuerier struct {
	runner
	tx    *sql.Tx
	d     dialect.Dialect
	ended func(context.Context, *sql.Tx) bool // Config.Ended
	cut   func(error) bool                    // Config.Unanswered
	heard func(error) bool                    // Config.Answered
	saves *savepoint.Stack                    // the transaction's open savepoints
	n     int                                 // the savepoint's number in saves; 0 for the transaction itself
	last  *atomic.Pointer[string]             // what BeforeEnd got
}

// BeforeEnd makes stmt run before the transaction ends, however that comes, until done is
// called. It is for what the connection would keep and nobody else can undo: the connection is
// back in the pool as soon as the transaction has ended. There is one such statement at a time.
func (q txQuerier) BeforeEnd(stmt string) (done func()) {
	q.last.Store(&stmt)
	return func() { q.last.CompareAndSwap(&stmt, nil) }
}

func (q txQuerier) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	q.settle(ctx)
	if err := q.saves.Check(q.n); err != nil {
		return nil, err
	}
	rows, err := q.runner.Query(ctx, query, args...)
	if err != nil {
		q.after(err)
		return nil, err
	}
	out := rows.(*rowsAdapter)
	out.saves, out.ctx = q.saves, ctx
	return rows, nil
}

func (q txQuerier) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	q.settle(ctx)
	if err := q.saves.Check(q.n); err != nil {
		return nil, err
	}
	res, err := q.runner.Exec(ctx, query, args...)
	if err != nil {
		q.after(err)
	}
	return res, err
}

// after records err, the error of a statement. When it is not the database's answer, settle
// asks whether the transaction is still there before anything else is sent on it, and not
// here, so that a statement whose context ended returns at once.
func (q txQuerier) after(err error) {
	q.saves.Failed(err)
	if q.cut != nil && q.cut(err) {
		q.saves.Doubt(err)
	}
}

// settle finds out whether the transaction is gone after a statement without an answer. The
// statements that follow return an error that says so then.
func (q txQuerier) settle(ctx context.Context) {
	if err := q.saves.Settle(); err != nil && q.ended != nil && q.ended(context.WithoutCancel(ctx), q.tx) {
		_ = q.saves.Lose(liteorm.ErrTransactionLost, err)
	}
}

// Begin sets a savepoint under a name unique within the transaction, so
// savepoints open at the same time never share one.
func (q txQuerier) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	q.settle(ctx)
	if err := cmp.Or(q.saves.Check(q.n), q.open.Check()); err != nil {
		return nil, err
	}
	n := q.saves.Next()
	name := fmt.Sprintf("liteorm_sp_%d", n)
	if _, err := q.tx.ExecContext(ctx, saveSavepointSQL(q.d, name)); err != nil {
		return nil, q.lost(ctx, err)
	}
	q.saves.Push(n)
	q.n = n
	return &savepointTx{txQuerier: q, name: name}, nil
}

type txAdapter struct {
	txQuerier
}

func newTxAdapter(tx *sql.Tx, cfg Config) *txAdapter {
	var shared struct { // by the transaction and its savepoints
		saves savepoint.Stack
		last  atomic.Pointer[string]
	}
	r := newRunner(tx, cfg)
	r.owner = tx
	return &txAdapter{txQuerier: txQuerier{
		runner: r,
		tx:     tx,
		d:      cfg.Dialect,
		ended:  cfg.Ended,
		cut:    cfg.Unanswered,
		heard:  cfg.Answered,
		saves:  &shared.saves,
		last:   &shared.last,
	}}
}

func (t *txAdapter) Commit(context.Context) error   { return t.end(t.commit) }
func (t *txAdapter) Rollback(context.Context) error { return t.end(t.tx.Rollback) }

// commit commits t.tx. When the COMMIT was sent and got no answer, the error says so.
func (t *txAdapter) commit() error {
	// A connection that an earlier statement broke takes no COMMIT, and not every driver says
	// so in the error of its Commit.
	broken := false
	if err := t.saves.LastFailed(); err != nil && t.heard != nil && !t.heard(err) && t.ended != nil && t.cut == nil { // else settle has asked
		ctx, cancel := context.WithTimeout(context.Background(), resetTimeout)
		broken = t.ended(ctx, t.tx)
		cancel()
	}
	err := t.tx.Commit()
	if err == nil || t.heard == nil || broken || t.heard(err) || errors.Is(err, sql.ErrTxDone) || errors.Is(err, driver.ErrBadConn) {
		return err
	}
	return fmt.Errorf("%w: %w", liteorm.ErrUnknownResult, err)
}

// end runs finish, the Commit or Rollback of t.tx. A transaction the database has ended
// has nothing to finish, but its connection goes back to the pool.
func (t *txAdapter) end(finish func() error) error {
	if done(t.tx) == nil { // else the rows are of what came after it on the connection
		t.open.CloseOthers(t.owner) // the server takes no statement while it sends them
	}
	defer t.open.Forget(t.owner)
	if last := t.last.Load(); last != nil {
		ctx, cancel := context.WithTimeout(context.Background(), resetTimeout)
		_, _ = t.tx.ExecContext(ctx, *last) // it fails when the connection is gone, and what it had too
		cancel()
	}
	t.settle(context.Background())
	if err := t.saves.Check(0); err != nil {
		_ = t.tx.Rollback()
		return err
	}
	return t.norm(finish())
}

// savepointTx is a nested transaction. Once it ends, or a savepoint set before
// it does, its methods return savepoint.ErrEnded. A Commit or Rollback whose
// statement fails leaves it open, unless it failed because the transaction is gone.
type savepointTx struct {
	txQuerier
	name string
}

func (s *savepointTx) Commit(ctx context.Context) error {
	s.settle(ctx)
	if err := cmp.Or(s.saves.Check(s.n), s.open.Check()); err != nil {
		return err
	}
	// Releasing a savepoint keeps its changes pending in the outer tx. A dialect
	// with no release statement (T-SQL: the SAVE TRANSACTION marker just
	// persists) makes it a no-op.
	return s.release(ctx)
}

func (s *savepointTx) Rollback(ctx context.Context) error {
	s.settle(ctx)
	if err := s.saves.Check(s.n); err != nil {
		return err
	}
	s.open.Close() // the server takes no statement while it sends rows
	if _, err := s.tx.ExecContext(ctx, rollbackToSavepointSQL(s.d, s.name)); err != nil {
		return s.lost(ctx, err)
	}
	return s.release(ctx)
}

func (s *savepointTx) release(ctx context.Context) error {
	if rel := releaseSavepointSQL(s.d, s.name); rel != "" {
		if _, err := s.tx.ExecContext(ctx, rel); err != nil {
			return s.lost(ctx, err)
		}
	} else if err := done(s.tx); err != nil {
		if ended := ctx.Err(); ended != nil { // which a statement would have said
			return fmt.Errorf("%w: %w", ended, err)
		}
		return err
	}
	s.saves.End(s.n)
	return nil
}

// done returns sql.ErrTxDone when tx has been committed or rolled back, as code that has
// the *sql.Tx may do, and sends nothing. A Stmt of no database is refused, but only by a
// transaction that is open.
func done(tx *sql.Tx) error {
	if err := tx.StmtContext(context.Background(), &sql.Stmt{}).Close(); errors.Is(err, sql.ErrTxDone) {
		return err
	}
	return nil
}

// lost returns err, the error of a statement that sets or ends a savepoint under ctx. When
// the statement failed because the whole transaction is gone, no other one is sent on it,
// and the error says so.
func (q txQuerier) lost(ctx context.Context, err error) error {
	err = q.failed(ctx, err)
	if q.ended == nil || !q.ended(context.WithoutCancel(ctx), q.tx) {
		return err
	}
	return q.saves.Lose(liteorm.ErrTransactionLost, err)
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
	_ liteorm.Querier        = (*Pool)(nil)
	_ liteorm.Beginner       = (*Pool)(nil)
	_ liteorm.ConnPinner     = (*Pool)(nil)
	_ liteorm.StatsProvider  = (*Pool)(nil)
	_ liteorm.PoolSizer      = (*Pool)(nil)
	_ liteorm.Pinger         = (*Pool)(nil)
	_ liteorm.Querier        = (*Conn)(nil)
	_ liteorm.Beginner       = (*Conn)(nil)
	_ liteorm.ConnPinner     = (*Conn)(nil)
	_ liteorm.Pinger         = (*Conn)(nil)
	_ liteorm.BackendTx      = (*txAdapter)(nil)
	_ liteorm.BackendTx      = (*savepointTx)(nil)
	_ liteorm.Rows           = (*rowsAdapter)(nil)
	_ liteorm.Result         = resultAdapter{}
	_ liteorm.LastInsertIder = resultAdapter{}
)
