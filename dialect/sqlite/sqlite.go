// Package sqlite is liteorm's SQLite backend. It wraps the sibling pure-Go
// driver gosqlite.org (it does NOT reimplement SQLite) and adapts its
// database/sql surface to liteorm's core contracts: Querier, Rows, Result,
// Beginner, Tx (with savepoint-nested Begin), the LastInsertIder, StatsProvider
// and ConnPinner capabilities, and SQLite error normalization via the driver's
// extended result codes.
package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"

	gosqlite "gosqlite.org"
	"gosqlite.org/vfs/crypto"
	"gosqlite.org/vfs/mvcc"
	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open opens a SQLite database and returns a liteorm.DB on the SQLite dialect.
// The dsn selects local or remote by shape:
//
//   - A local path or file: URI ("app.db", "file:app.db?…") opens an in-process
//     database via gosqlite.org with the production pragma preset (WAL +
//     busy_timeout=5s + foreign_keys=on). ":memory:" opens an in-memory database
//     shared by every connection of the returned handle and released by Close
//     (see OpenConfig); it takes the same preset except WAL, as its journal is
//     always in memory.
//
//   - A URL-scheme DSN whose scheme is not "file" — e.g.
//     "quicsql://host:7777/app?transport=h2&token=…" — opens a REMOTE quicSQL
//     server instead. This uses gosqlite's registered remote-scheme dispatch, so
//     the caller must blank-import the driver once to register the scheme:
//
//     import _ "quicsql.net/client/sqldriver"
//
//     Open connects to the server before it returns, so an unreachable or
//     unregistered remote is an error from Open.
//
// Both handles expose the same ORM and query-builder surface; for the remote
// feature scope (search, changeset, whole-object large objects), the mTLS /
// keyring path and read-only transactions, see WrapDB.
func Open(dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	if isRemoteDSN(dsn) {
		// gosqlite's RegisterRemoteScheme hook lets the built-in "sqlite" driver
		// dispatch a quicsql:// DSN to the network driver; WrapDB then adapts the
		// resulting *sql.DB, which the SQLite subpackages detect as remote.
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, err
		}
		if err := pingRemote(context.Background(), db); err != nil {
			_ = db.Close()
			return nil, err
		}
		return WrapDB(db, opts...), nil
	}
	return OpenConfig(gosqlite.Config{
		Path:    dsn,
		Pragmas: gosqlite.RecommendedPragmas(),
	}, opts...)
}

// pingRemote checks that the server behind a remote *sql.DB answers. It runs a
// statement rather than relying on PingContext alone: a remote driver may open
// a connection without a round trip and have nothing to ping (the quicSQL
// driver reaches the server on the first statement), so only a statement
// proves the server is reachable and accepts the credentials.
func pingRemote(ctx context.Context, db *sql.DB) error {
	var one int
	return db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// isRemoteDSN reports whether dsn targets a remote backend: a URL-shaped DSN
// ("scheme://…") whose scheme is not the local "file". A bare path and ":memory:"
// have no "://" and open in-process; a file: URI is local too.
func isRemoteDSN(dsn string) bool {
	i := strings.Index(dsn, "://")
	// The "://" must be the scheme separator: nothing before it may contain a
	// colon. Otherwise a local file: URI carrying "://" in a path/query value
	// (e.g. "file:app.db?x=a://b") would be misread as a "file:app.db?x=a" scheme
	// and wrongly dispatched to the network driver.
	if i <= 0 || strings.IndexByte(dsn[:i], ':') != -1 {
		return false
	}
	return !strings.EqualFold(dsn[:i], "file")
}

// OpenConfig opens SQLite from a full gosqlite.Config, for callers that need a
// custom VFS or non-default pragmas/pool sizing. The returned liteorm.DB carries
// the SQLite dialect. For at-rest encryption use OpenEncrypted or
// OpenEncryptedConfig, which register the cipher VFS for you.
//
// An in-memory configuration — Path ":memory:" or "file::memory:", or Mode
// ModeMemory without CacheShared, and no VFS — opens one in-memory database for
// the whole handle: every pooled connection sees the same data, the database is
// private to this handle (a second Open(":memory:") starts empty), it survives
// idle connections being closed, and it is released by Close. Readers see the
// last committed state while a write transaction is open on another connection,
// and writes serialize as they do on a file. The journal of an in-memory
// database is always kept in memory, so a JournalMode pragma is ignored.
func OpenConfig(cfg gosqlite.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	if isPrivateMemory(cfg) {
		return openMemory(cfg, opts...)
	}
	g, err := gosqlite.Open(cfg)
	if err != nil {
		return nil, err
	}
	return liteorm.New(&conn{gdb: g}, sqlgen.SQLite, opts...), nil
}

// isPrivateMemory reports whether cfg asks for SQLite's plain in-memory database,
// which is private to each connection. A named shared-cache memory database is
// process-wide by request and is opened as given.
func isPrivateMemory(cfg gosqlite.Config) bool {
	if cfg.VFS != "" || cfg.Cache == gosqlite.CacheShared {
		return false
	}
	return cfg.Path == gosqlite.InMemory || cfg.Path == "file::memory:" || cfg.Mode == gosqlite.ModeMemory
}

// openMemory opens an in-memory database shared by every connection of one
// handle. The pages live in a multi-version in-memory VFS registered for this
// handle alone (readers keep a committed snapshot while a writer works, as WAL
// gives a file). The VFS drops a database once no connection has it open, so a
// keeper connection outside the pool holds it for the handle's lifetime; Close
// releases the keeper, drains the pool and unregisters the VFS.
func openMemory(cfg gosqlite.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	name, fs, err := mvcc.New(mvcc.Options{})
	if err != nil {
		return nil, err
	}
	var closer io.Closer = fs
	if cfg.VFSCloser != nil {
		closer = closers{fs, cfg.VFSCloser}
	}
	cfg.Path = "/main" // a leading slash shares the database across the VFS's connections
	cfg.Mode = ""
	cfg.VFS = name
	cfg.VFSCloser = closer
	cfg.Pragmas.JournalMode = ""
	g, err := gosqlite.Open(cfg) // closes cfg.VFSCloser itself on failure
	if err != nil {
		return nil, err
	}
	kcfg := cfg
	kcfg.VFSCloser = nil
	kc, err := gosqlite.NewConnector(gosqlite.BuildDSN(kcfg))
	if err == nil {
		var keep driver.Conn
		if keep, err = kc.Connect(context.Background()); err == nil {
			return liteorm.New(&conn{gdb: g, keep: keep}, sqlgen.SQLite, opts...), nil
		}
	}
	_ = g.Close()
	return nil, fmt.Errorf("sqlite: open in-memory keeper connection: %w", err)
}

// closers closes each in order, returning the first error.
type closers []io.Closer

func (cs closers) Close() error {
	var first error
	for _, c := range cs {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// OpenEncrypted opens an at-rest-encrypted SQLite database at path using the
// default Adiantum cipher (a 32-byte key). Encryption refuses ":memory:" (there
// is nothing to encrypt at rest). The recommended pragma preset still applies.
// For AES-XTS, a non-default page size, or a passphrase-derived key, use
// OpenEncryptedConfig.
func OpenEncrypted(path string, key []byte, opts ...liteorm.Option) (*liteorm.DB, error) {
	return OpenEncryptedConfig(gosqlite.Config{
		Path:    path,
		Pragmas: gosqlite.RecommendedPragmas(),
	}, crypto.Options{Key: key}, opts...)
}

// OpenEncryptedConfig opens an at-rest-encrypted SQLite database from a full
// gosqlite.Config plus crypto.Options, for callers that need AES-XTS
// (crypto.AESXTS, a 64-byte key), a non-default PageSize, a passphrase-derived
// key (crypto.DeriveKey), or custom pragmas/pool sizing. The cipher is a VFS that
// gosqlite.org/vfs/crypto registers and tears down on Close, so cfg.VFS must be
// empty. Encryption refuses an in-memory database.
//
// The page-level cipher format is a stable on-disk contract: an encrypted file
// always reopens with the key and cipher it was created with. When reopening an
// existing database created with a non-default page size, set
// crypto.Options.PageSize to match its PRAGMA page_size (it defaults to 4096); a
// mismatch fails to decrypt.
func OpenEncryptedConfig(cfg gosqlite.Config, copts crypto.Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	g, err := crypto.Open(cfg, copts)
	if err != nil {
		return nil, err
	}
	return liteorm.New(&conn{gdb: g}, sqlgen.SQLite, opts...), nil
}

// Wrap adapts a *gosqlite.DB that was opened by an external means — typically a
// VFS package such as gosqlite.org/vfs/vault (compressed/encrypted containers) —
// into a liteorm.DB on the SQLite dialect. It is the seam the dialect's own
// subpackages use to adopt a DB whose opening they own; ordinary callers use
// Open / OpenEncrypted / a vault entry point instead. The returned liteorm.DB
// owns g: its Close drains the pool and runs any VFS teardown g carries.
func Wrap(g *gosqlite.DB, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(&conn{gdb: g}, sqlgen.SQLite, opts...)
}

// Conn returns the underlying *gosqlite.DB for a liteorm.Session opened by this
// package, giving the SQLite-specific subpackages (search, changeset) access to
// gosqlite's typed surface (vec, FTS5, sessions) and the blobstore engine.
// The second result is false for any other backend or for a transaction handle
// (those features operate at the database level). It never leaks a gosqlite type
// into the core: this lives in the SQLite backend, which already depends on it.
func Conn(sess liteorm.Session) (*gosqlite.DB, bool) {
	qp, ok := sess.(interface{ Querier() liteorm.Querier })
	if !ok {
		return nil, false
	}
	c, ok := qp.Querier().(*conn)
	if !ok {
		return nil, false
	}
	return c.gdb, true
}

// ErrUnsupportedBackend is returned, before any statement runs, when a session
// cannot carry a SQLite-specific operation of this package or of its search, lob
// and changeset subpackages: a session on another dialect, a transaction or
// remote handle where the operation needs the database opened in-process by this
// package, or a remote handle that cannot run the operation over the wire. Each
// operation's documentation says which sessions it takes; an error that names
// the operation or option wraps this sentinel.
var ErrUnsupportedBackend = errors.New("sqlite: session does not support this operation")

var (
	errNoPin     = fmt.Errorf("%w: Pin requires a *liteorm.DB opened by dialect/sqlite", ErrUnsupportedBackend)
	errNoPinConn = fmt.Errorf("%w: PinConn requires a *liteorm.DB opened by dialect/sqlite", ErrUnsupportedBackend)
)

// Pin acquires a single dedicated connection from sess's pool and returns it
// both as a liteorm.Session (so liteorm repos and raw exec run on exactly this
// physical connection) and as the gosqlite *Conn — the receiver for connection-
// scoped features such as the SESSION/changeset extension. Call release when
// done to return the connection to the pool; until then the *Conn stays valid.
// sess must be a *liteorm.DB opened by this package (not a transaction); any
// other session returns an error wrapping ErrUnsupportedBackend. The bound DB
// inherits sess's logger, WithSQLArgs and observers.
func Pin(ctx context.Context, sess liteorm.Session) (bound *liteorm.DB, gc *gosqlite.Conn, release func() error, err error) {
	parent, ok := sess.(*liteorm.DB)
	if !ok {
		return nil, nil, nil, errNoPin
	}
	g, ok := Conn(parent)
	if !ok {
		return nil, nil, nil, errNoPin
	}
	sc, err := g.Conn(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := sc.Raw(func(driverConn any) error {
		c, ok := driverConn.(*gosqlite.Conn)
		if !ok {
			return fmt.Errorf("sqlite: unexpected driver conn %T", driverConn)
		}
		gc = c
		return nil
	}); err != nil {
		_ = sc.Close()
		return nil, nil, nil, err
	}
	return liteorm.New(&pinnedConn{sc: sc}, sqlgen.SQLite, inheritOptions(parent)...), gc, sc.Close, nil
}

// inheritOptions carries parent's statement observability onto a handle bound to
// one of its connections: the logger, the WithSQLArgs setting and the observers.
// Statements on the bound handle (e.g. SESSION/changeset capture) are then logged
// and observed exactly as on parent.
func inheritOptions(parent *liteorm.DB) []liteorm.Option {
	return []liteorm.Option{
		liteorm.WithLogger(parent.Logger()),
		liteorm.WithSQLArgs(parent.LogArgs()),
		liteorm.WithObserver(parent.Observers()...),
	}
}

// PinConn acquires a single dedicated connection from sess's pool and returns it
// both as a liteorm.DB bound to exactly that physical connection and as the raw
// *sql.Conn — the receiver for blobstore.Store.OnConn, so large-object content
// writes can join a transaction the caller drives on this connection (it is how
// liteorm.org/dialect/sqlite/lob's InTx makes content writes atomic with the row).
// Call release to return the connection to the pool. sess must be a *liteorm.DB
// opened by this package; any other session returns an error wrapping
// ErrUnsupportedBackend. The bound DB inherits sess's logger, WithSQLArgs and
// observers.
func PinConn(ctx context.Context, sess liteorm.Session) (bound *liteorm.DB, sc *sql.Conn, release func() error, err error) {
	parent, ok := sess.(*liteorm.DB)
	if !ok {
		return nil, nil, nil, errNoPinConn
	}
	g, ok := Conn(parent)
	if !ok {
		return nil, nil, nil, errNoPinConn
	}
	sc, err = g.Conn(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	bound = liteorm.New(&pinnedConn{sc: sc}, sqlgen.SQLite, inheritOptions(parent)...)
	return bound, sc, sc.Close, nil
}

// conn adapts a *gosqlite.DB (which embeds *sql.DB) to liteorm.Querier +
// liteorm.Beginner + io.Closer.
type conn struct {
	gdb  *gosqlite.DB
	keep driver.Conn // holds an in-memory database open for the handle's lifetime; nil otherwise
}

// pinnedConn adapts a single pooled *sql.Conn to the core contracts via the
// shared sqladapter helpers. It deliberately has no Close: the pinned connection
// is released via the func Pin returns, not by closing the session.
type pinnedConn struct {
	sc     *sql.Conn
	remote bool // sc is a remote (quicSQL) connection, bound by WrapConn
}

func (p *pinnedConn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := p.sc.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return sqladapter.WrapRows(rows, normalizeError), nil
}

func (p *pinnedConn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	res, err := p.sc.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return sqladapter.WrapResult(res), nil
}

func (p *pinnedConn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return p.BeginTx(ctx, liteorm.TxOptions{})
}

// BeginTx begins a transaction on the pinned connection. A ReadOnly transaction
// refuses writes (see beginReadOnly) on a local connection and is an error on a
// remote one.
func (p *pinnedConn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if p.remote {
		if err := checkRemoteTx(opts); err != nil {
			return nil, err
		}
		return sqladapter.BeginTx(ctx, p.sc, sqlgen.SQLite, normalizeError, opts)
	}
	if opts.ReadOnly {
		return beginReadOnly(ctx, p.sc, opts, false)
	}
	return sqladapter.BeginTx(ctx, p.sc, sqlgen.SQLite, normalizeError, opts)
}

// RunOnConn runs fn on the pinned connection itself: it is already one
// connection, satisfying liteorm.ConnPinner.
func (p *pinnedConn) RunOnConn(_ context.Context, fn func(q liteorm.Querier) error) error {
	return fn(p)
}

// RunOnConn takes one connection from the pool, runs fn on it, and returns it
// to the pool, satisfying liteorm.ConnPinner.
func (c *conn) RunOnConn(ctx context.Context, fn func(q liteorm.Querier) error) error {
	sc, err := c.gdb.Conn(ctx)
	if err != nil {
		return normalizeError(err)
	}
	defer func() { _ = sc.Close() }()
	return fn(&pinnedConn{sc: sc})
}

func (c *conn) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	rows, err := c.gdb.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return sqladapter.WrapRows(rows, normalizeError), nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	res, err := c.gdb.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, normalizeError(err)
	}
	return sqladapter.WrapResult(res), nil
}

func (c *conn) Begin(ctx context.Context) (liteorm.Tx, error) {
	return c.BeginTx(ctx, liteorm.TxOptions{})
}

// BeginTx begins a transaction on a pooled connection. A ReadOnly transaction
// holds its connection until it ends and refuses writes (see beginReadOnly).
func (c *conn) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.Tx, error) {
	if opts.ReadOnly {
		sc, err := c.gdb.Conn(ctx)
		if err != nil {
			return nil, normalizeError(err)
		}
		return beginReadOnly(ctx, sc, opts, true)
	}
	return sqladapter.BeginTx(ctx, c.gdb.DB, sqlgen.SQLite, normalizeError, opts)
}

// Close drains the pool and releases any gosqlite VFS handles. An in-memory
// database's keeper connection closes first, so the VFS is free to unregister.
func (c *conn) Close() error {
	if c.keep != nil {
		if err := c.keep.Close(); err != nil {
			return err
		}
		c.keep = nil
	}
	return c.gdb.Close()
}

// Stats reports the database/sql connection-pool statistics of the underlying
// gosqlite pool, satisfying liteorm.StatsProvider.
func (c *conn) Stats() liteorm.PoolStats {
	s := c.gdb.Stats()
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

// SQLite result codes liteorm classifies: extended codes, matched first, and
// primary codes, which cover every extended code that shares them.
const (
	sqliteConstraintUnique     = 2067
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintRowid      = 2579
	sqliteConstraintForeignKey = 787
	sqliteConstraintNotNull    = 1299
	sqliteConstraintCheck      = 275
	sqliteBusySnapshot         = 517

	sqliteBusy     = 5
	sqliteLocked   = 6
	sqliteReadOnly = 8
)

// sentinelByExtendedCode maps an extended result code to its liteorm sentinel.
// It is consulted before the primary code: SQLITE_BUSY_SNAPSHOT is a BUSY, but it
// reports a snapshot conflict that only a retry of the whole transaction
// resolves, not a lock wait.
var sentinelByExtendedCode = map[int]error{
	sqliteConstraintUnique:     liteorm.ErrUniqueViolation,
	sqliteConstraintPrimaryKey: liteorm.ErrUniqueViolation,
	sqliteConstraintRowid:      liteorm.ErrUniqueViolation,
	sqliteConstraintForeignKey: liteorm.ErrForeignKey,
	sqliteConstraintNotNull:    liteorm.ErrNotNull,
	sqliteConstraintCheck:      liteorm.ErrCheck,
	sqliteBusySnapshot:         liteorm.ErrSerialization,
}

// sentinelByPrimaryCode maps a primary result code, the low byte of an extended
// code, to its liteorm sentinel.
var sentinelByPrimaryCode = map[int]error{
	sqliteBusy:     liteorm.ErrLockTimeout, // the lock wait outlasted the busy timeout
	sqliteLocked:   liteorm.ErrLockTimeout,
	sqliteReadOnly: liteorm.ErrReadOnly, // a query-only connection or a read-only file
}

// normalizeError maps SQLite constraint/lock errors to liteorm sentinels using
// the driver's EXTENDED result codes (gosqlite's Code() masks to the primary
// code, so ExtendedCode() is required to tell unique/FK/not-null/check apart).
// Dual-wraps so both errors.Is (sentinel) and errors.As (driver error) stay
// reachable.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	var ec interface{ ExtendedCode() int }
	var co interface{ Code() int }
	var ext int
	switch {
	case errors.As(err, &ec):
		ext = ec.ExtendedCode()
	case errors.As(err, &co):
		ext = co.Code()
	default:
		return err
	}
	if sentinel, ok := sentinelByExtendedCode[ext]; ok {
		return sqlerr.Wrap(sentinel, err)
	}
	return sqlerr.Classify(sentinelByPrimaryCode, ext&0xff, err)
}

// Compile-time checks that the adapters satisfy the core contracts.
var (
	_ liteorm.Querier       = (*conn)(nil)
	_ liteorm.Beginner      = (*conn)(nil)
	_ liteorm.ConnPinner    = (*conn)(nil)
	_ liteorm.ConnPinner    = (*pinnedConn)(nil)
	_ liteorm.StatsProvider = (*conn)(nil)
	_ liteorm.Querier       = (*pinnedConn)(nil)
	_ liteorm.Beginner      = (*pinnedConn)(nil)
)
