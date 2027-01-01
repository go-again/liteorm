// Package sqlite is liteorm's SQLite backend. It wraps the sibling pure-Go
// driver gosqlite.org (it does NOT reimplement SQLite) and adapts its
// database/sql surface to liteorm's core contracts: Querier, Rows, Result,
// Beginner, BackendTx (with savepoint-nested Begin), the LastInsertIder, StatsProvider
// and ConnPinner capabilities, and SQLite error normalization via the driver's
// extended result codes.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	gosqlite "gosqlite.org"
	"gosqlite.org/vfs/crypto"
	"gosqlite.org/vfs/mvcc"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/internal/plainpath"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/internal/unsupported"
)

// Open opens a SQLite database and returns a liteorm.DB on the SQLite dialect.
// The dsn selects local or remote by shape:
//
//   - A local path ("app.db") opens an in-process database via gosqlite.org
//     with the production pragma preset (WAL + busy_timeout=5s +
//     foreign_keys=on), and a read-write transaction begins with BEGIN
//     IMMEDIATE (see OpenConfig). ":memory:" opens an in-memory database
//     shared by every connection of the returned handle and released by Close
//     (see OpenConfig); it takes the same preset except WAL, as its journal is
//     always in memory. A path takes no parameters: "app.db?busy_timeout=10000"
//     is an error that gives the URI to use, not a file of that name, whose own
//     URI is "file:app.db%3Fbusy_timeout=10000".
//
//   - A SQLite URI ("file:app.db?mode=ro&_pragma=busy_timeout(10000)") opens
//     the file its percent-decoded path names, with the same preset and
//     transaction default, and its query parameters configure the database:
//     SQLite's own (mode, cache, vfs, immutable …) and the driver's (_txlock,
//     _pragma, _time_format, _timezone and the shorthand pragma flags such as
//     _busy_timeout or _fk). A pragma the URI sets replaces the preset's value
//     for it, and _txlock replaces the transaction default. A parameter the
//     driver does not know is an error from Open unless the URI sets
//     _strict=0. An in-memory URI ("file::memory:", or mode=memory without
//     cache=shared) opens a database private to the handle, as ":memory:"
//     does; with cache=shared it is the process-wide named database.
//
//   - A DSN that starts with a URL scheme other than "file" — e.g.
//     "quicsql://host:7777/app?transport=h2&token=…" — opens a REMOTE quicSQL
//     server instead. A path that merely contains "://" ("./a://b.db") is
//     local. This uses gosqlite's registered remote-scheme dispatch, so
//     the caller must blank-import the driver once to register the scheme:
//
//     import _ "quicsql.net/client/sqldriver"
//
//     Open connects to the server before it returns, so an unreachable or
//     unregistered remote is an error from Open.
//
// Every time.Time argument is bound in UTC — a time.Time, a non-nil
// *time.Time, a sql.NamedArg holding one, or a driver.Valuer whose value is one
// (such as sql.NullTime) — so the stored text is the instant's UTC wall clock,
// it reads back as that instant in UTC, and a filter on the same instant in any
// zone matches it. Every opener of this package binds times this way. A URI's
// _timezone parameter makes the driver write and read times in that zone
// instead.
//
// Both handles expose the same ORM and query-builder surface; for the remote
// feature scope (search, changeset, whole-object large objects), the mTLS /
// keyring path and read-only transactions, see WrapDB.
//
// ctx governs the work Open does before it returns. A ctx that is already done
// fails Open before anything is opened or created, with an error matching
// ctx.Err(). Otherwise, for a local database, ctx bounds the first connection:
// it is checked before the database file is opened, and the check statement
// that follows, which surfaces a rejected pragma or URI parameter, is
// interrupted when ctx ends; the file open and the pragmas a connection applies
// are not interruptible once begun. For a remote DSN, ctx bounds the
// reachability check, a statement sent to the server. On any error Open
// releases what it opened: the pool, a registered VFS and an in-memory
// database. The returned handle does not keep ctx; each statement takes its
// own.
//
// The handle's Close may be called from several goroutines and more than once;
// after one has succeeded, the others return nil. It does not wait for a
// transaction, rows or a pinned connection still in use: on a database file they
// keep working until they finish. A database that lives in a VFS of its own — an
// in-memory one, an encrypted one, a vault — can't be released while a
// connection has it open, so its Close returns an error wrapping
// gosqlite.org/vfs.ErrInUse then: finish that work, which can still complete,
// and call Close again.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	if isRemoteDSN(dsn) {
		// gosqlite's RegisterRemoteScheme hook lets its database/sql driver
		// dispatch a quicsql:// DSN to the network driver; WrapDB then adapts the
		// resulting *sql.DB, which the SQLite subpackages detect as remote.
		// DriverName is the name gosqlite registers itself under, whichever that is.
		db, err := sql.Open(gosqlite.DriverName, dsn)
		if err != nil {
			return nil, err
		}
		if err := pingRemote(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
		return WrapDB(db, opts...), nil
	}
	if _, ok := cutFileScheme(dsn); ok {
		cfg, err := parseFileURI(dsn)
		if err != nil {
			return nil, err
		}
		return OpenConfig(ctx, cfg, opts...)
	}
	if err := checkPlainPath(dsn); err != nil {
		return nil, err
	}
	return OpenConfig(ctx, gosqlite.Config{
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

// isRemoteDSN reports whether dsn targets a remote backend: it starts with a
// URL scheme (RFC 3986: a letter, then letters, digits, "+", "-" and ".") other
// than "file", followed by "://". Everything else is local: ":memory:", a file:
// URI, and a path, which may hold "://" further on ("./a://b.db"). A one-letter
// scheme is a Windows drive. Whether the scheme is registered is the driver's to
// say: it refuses one that is not, naming it.
func isRemoteDSN(dsn string) bool {
	scheme, _, ok := strings.Cut(dsn, "://")
	if !ok || len(scheme) < 2 || strings.EqualFold(scheme, "file") {
		return false
	}
	for i, c := range []byte(scheme) {
		letter := 'a' <= c|0x20 && c|0x20 <= 'z'
		if !letter && (i == 0 || !strings.ContainsRune("0123456789+-.", rune(c))) {
			return false
		}
	}
	return true
}

// cutFileScheme returns the rest of a SQLite URI after its "file:" scheme, which
// is matched in any case, and whether dsn is one.
func cutFileScheme(dsn string) (string, bool) {
	if len(dsn) < len(uriScheme) || !strings.EqualFold(dsn[:len(uriScheme)], uriScheme) {
		return "", false
	}
	return dsn[len(uriScheme):], true
}

// OpenConfig opens SQLite from a full gosqlite.Config, for callers that need a
// custom VFS or non-default pragmas/pool sizing. The returned liteorm.DB carries
// the SQLite dialect. For at-rest encryption use OpenEncrypted or
// OpenEncryptedConfig, which register the cipher VFS for you.
//
// An in-memory configuration — Path ":memory:" or "file::memory:", or Mode
// ModeMemory without CacheShared, and no VFS — opens one in-memory database for
// the whole handle: every pooled connection sees the same data, the database is
// private to this handle (a second Open(ctx, ":memory:") starts empty), it survives
// idle connections being closed, and it is released by Close. Readers see the
// last committed state while a write transaction is open on another connection,
// and writes serialize as they do on a file. The journal of an in-memory
// database is always kept in memory, so a JournalMode pragma is ignored.
//
// A read-write transaction begins with BEGIN IMMEDIATE unless cfg.TxLock says
// otherwise, taking the database's write lock up front: a transaction that
// reads and then writes waits its turn under busy_timeout when it begins,
// rather than failing when it tries to upgrade its read to a write while
// another connection writes (busy_timeout cannot retry that). A read-only
// transaction (liteorm.TxOptions.ReadOnly) begins deferred and never takes the
// write lock. Set cfg.TxLock to "deferred" or "exclusive" to choose otherwise.
//
// ctx governs the open as it does for Open's local databases. On an error
// OpenConfig closes cfg.VFSCloser, as gosqlite.Open does; the returned handle
// owns it otherwise and closes it after the pool.
func OpenConfig(ctx context.Context, cfg gosqlite.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := ctx.Err(); err != nil {
		closeVFS(cfg)
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	cfg = withDefaultTxLock(cfg)
	if isPrivateMemory(cfg) {
		return openMemory(ctx, cfg, opts...)
	}
	g, err := openWhenFree(ctx, cfg, func() (*gosqlite.DB, error) {
		return gosqlite.Open(ctx, cfg) // closes cfg.VFSCloser itself on failure
	})
	if err != nil {
		return nil, err
	}
	return liteorm.New(newConn(g, zoneOf(cfg.URIParams)), sqlgen.SQLite, opts...), nil
}

// openWhenFree calls open, which opens cfg, and again for as long as the busy timeout while
// the file is locked. SQLite itself doesn't wait for the lock with which a connection
// switches the file to WAL, so the programs that open a new file at once would fail but one.
func openWhenFree(ctx context.Context, cfg gosqlite.Config, open func() (*gosqlite.DB, error)) (*gosqlite.DB, error) {
	for end := time.Now().Add(busyTimeout(cfg)); ; {
		db, err := open()
		if err == nil || cfg.VFSCloser != nil || !errors.Is(normalizeError(err), liteorm.ErrLockTimeout) || time.Now().After(end) {
			return db, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", ctx.Err(), err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// closeVFS closes cfg.VFSCloser, if any, for an open that fails before
// gosqlite.Open takes ownership of it.
func closeVFS(cfg gosqlite.Config) {
	if cfg.VFSCloser != nil {
		_ = cfg.VFSCloser.Close()
	}
}

// defaultTxLock is the transaction lock mode the local openers use when
// gosqlite.Config.TxLock is empty (see OpenConfig).
const defaultTxLock = "immediate"

// withDefaultTxLock returns cfg with TxLock set to defaultTxLock when the caller
// left it empty.
func withDefaultTxLock(cfg gosqlite.Config) gosqlite.Config {
	if cfg.TxLock == "" {
		cfg.TxLock = defaultTxLock
	}
	return cfg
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
// gives a file). The VFS keeps the database until it is closed, so the database
// lives as long as the handle, whatever connections the pool holds; Close drains
// the pool and closes the VFS.
func openMemory(ctx context.Context, cfg gosqlite.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	name, fs, err := mvcc.New(mvcc.Options{})
	if err != nil {
		closeVFS(cfg)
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
	g, err := gosqlite.Open(ctx, cfg) // closes cfg.VFSCloser itself on failure
	if err != nil {
		return nil, err
	}
	return liteorm.New(newConn(g, zoneOf(cfg.URIParams)), sqlgen.SQLite, opts...), nil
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
// is nothing to encrypt at rest). The recommended pragma preset and the
// BEGIN IMMEDIATE default for read-write transactions still apply.
// For AES-XTS, a non-default page size, or a passphrase-derived key, use
// OpenEncryptedConfig, which also sets what a DSN would in parameters: a path with
// "?name=value" behind it is an error here. ctx governs the open as described there.
func OpenEncrypted(ctx context.Context, path string, key []byte, opts ...liteorm.Option) (*liteorm.DB, error) {
	if _, _, ok := plainpath.Cut(path); ok {
		return nil, fmt.Errorf("sqlite: OpenEncrypted: the path %q has parameters, which would become part of the file's name; OpenEncryptedConfig sets them, and takes a path as it is", path)
	}
	return OpenEncryptedConfig(ctx, gosqlite.Config{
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
//
// Transactions take the same lock as OpenConfig's: BEGIN IMMEDIATE for a
// read-write transaction unless cfg.TxLock says otherwise.
//
// ctx governs the open as it does for OpenConfig. A ctx that is already done
// fails before the cipher VFS is registered and before any file is created;
// otherwise ctx bounds the first connection through the cipher VFS. On an error
// the VFS is unregistered, the pool closed and cfg.VFSCloser closed; the
// returned handle owns cfg.VFSCloser otherwise and closes it after the cipher
// VFS.
func OpenEncryptedConfig(ctx context.Context, cfg gosqlite.Config, copts crypto.Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	g, err := openWhenFree(ctx, cfg, func() (*gosqlite.DB, error) { return crypto.Open(ctx, withDefaultTxLock(cfg), copts) })
	if err != nil {
		return nil, err
	}
	return liteorm.New(newConn(g, zoneOf(cfg.URIParams)), sqlgen.SQLite, opts...), nil
}

// WrapNative adapts a *gosqlite.DB that was opened by an external means — typically a
// VFS package such as gosqlite.org/vfs/vault (compressed/encrypted containers) —
// into a liteorm.DB on the SQLite dialect. It is the seam the dialect's own
// subpackages use to adopt a DB whose opening they own; ordinary callers use
// Open / OpenEncrypted / a vault entry point instead. The returned liteorm.DB
// owns g: its Close drains the pool and runs any VFS teardown g carries.
func WrapNative(g *gosqlite.DB, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(newConn(g, textZone{}), sqlgen.SQLite, opts...)
}

// Native returns the *gosqlite.DB under a session this package opened
// in-process (Open on a path or file: URI, OpenConfig, OpenEncrypted, WrapNative, a
// vault), for gosqlite's own surface: vec, FTS5, sessions, the blobstore engine
// and VFS maintenance such as a vault checkpoint. The second result is false for
// a session of another backend, a remote session (see SQLDB) and a transaction
// handle, as those features operate on the database.
func Native(sess liteorm.Session) (*gosqlite.DB, bool) {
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

// ErrUnsupportedSession is returned, before any statement runs, when a session
// cannot carry a SQLite-specific operation of this package or of its search, lob
// and changeset subpackages: a session on another dialect, a transaction or
// remote handle where the operation needs the database opened in-process by this
// package, or a remote handle that cannot run the operation over the wire. Each
// operation's documentation says which sessions it takes; an error that names
// the operation or option wraps this sentinel. It matches liteorm.ErrUnsupported.
var ErrUnsupportedSession = unsupported.Mark(errors.New("sqlite: session does not support this operation"))

var (
	errNoPin     = fmt.Errorf("%w: PinNative requires a *liteorm.DB opened by dialect/sqlite", ErrUnsupportedSession)
	errNoPinConn = fmt.Errorf("%w: PinConn requires a *liteorm.DB opened by dialect/sqlite", ErrUnsupportedSession)
)

// PinNative acquires a single dedicated connection from sess's pool and returns it
// both as a liteorm.Session (so liteorm repos and raw exec run on exactly this
// physical connection) and as the gosqlite *Conn — the receiver for connection-
// scoped features such as the SESSION/changeset extension. Call release when
// done to return the connection to the pool; until then the *Conn stays valid.
//
// release ends what bound left open: it closes open rows and rolls back an open
// transaction, and then returns an error, since the transaction's writes are
// lost. It does so even when ctx is done. Using bound after release is an error
// wrapping sql.ErrConnDone.
//
// sess must be a *liteorm.DB opened by this package (not a transaction); any
// other session returns an error wrapping ErrUnsupportedSession. The bound DB
// inherits sess's logger, WithLogArgs and observers.
func PinNative(ctx context.Context, sess liteorm.Session) (bound *liteorm.DB, gc *gosqlite.Conn, release func() error, err error) {
	parent, ok := sess.(*liteorm.DB)
	if !ok {
		return nil, nil, nil, errNoPin
	}
	g, ok := Native(parent)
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
	bound, release = pin(ctx, sc, parent)
	return bound, gc, release, nil
}

// inheritOptions carries parent's settings onto a handle bound to one of its
// connections: the logger, the WithLogArgs setting, the observers, the
// WithStrictScan, WithNullAsZero and WithOptionalRowLocks settings and the clock.
// Statements on the bound handle (e.g. SESSION/changeset capture) are then logged,
// observed and scanned exactly as on parent.
func inheritOptions(parent *liteorm.DB) []liteorm.Option {
	return []liteorm.Option{
		liteorm.WithLogger(parent.Logger()),
		liteorm.WithLogArgs(parent.LogArgs()),
		liteorm.WithObserver(parent.Observers()...),
		liteorm.WithStrictScan(parent.StrictScan()),
		liteorm.WithNullAsZero(parent.NullAsZero()),
		liteorm.WithOptionalRowLocks(parent.OptionalRowLocks()),
		liteorm.WithClock(parent.Now),
	}
}

// PinConn acquires a single dedicated connection from sess's pool and returns it
// both as a liteorm.DB bound to exactly that physical connection and as the raw
// *sql.Conn — the receiver for blobstore.Store.OnConn, so large-object content
// writes can join a transaction the caller drives on this connection (it is how
// liteorm.org/dialect/sqlite/lob's InTx makes content writes atomic with the row).
// Call release to return the connection to the pool; it ends the rows and the
// transaction bound left open, and reports the transaction, as PinNative's does. A
// transaction or rows opened on sc itself are the caller's to end first: release
// waits for them.
//
// sess must be a *liteorm.DB opened by this package; any other session returns
// an error wrapping ErrUnsupportedSession. The bound DB inherits sess's logger,
// WithLogArgs and observers.
func PinConn(ctx context.Context, sess liteorm.Session) (bound *liteorm.DB, sc *sql.Conn, release func() error, err error) {
	parent, ok := sess.(*liteorm.DB)
	if !ok {
		return nil, nil, nil, errNoPinConn
	}
	g, ok := Native(parent)
	if !ok {
		return nil, nil, nil, errNoPinConn
	}
	sc, err = g.Conn(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	bound, release = pin(ctx, sc, parent)
	return bound, sc, release, nil
}

// conn adapts a *gosqlite.DB (which embeds *sql.DB) to the core contracts
// through the shared database/sql adapter, adding the VFS teardown on Close and
// the gosqlite handle Conn returns. Connections it pins carry its config, so a
// read-only transaction begins the same way on the pool and on a pinned
// connection.
type conn struct {
	*sqladapter.Pool
	gdb *gosqlite.DB      // never modified, so Native and SQLDB may read it during a Close
	cfg sqladapter.Config // its localConfig

	closeMu sync.Mutex  // serializes Close; guards the fields below
	closing gosqlite.DB // gdb's copy, whose Close clears its fields as it releases them
}

func newConn(g *gosqlite.DB, zone textZone) *conn {
	cfg := localConfig(zone)
	return &conn{Pool: sqladapter.NewPool(g.DB, cfg), gdb: g, cfg: cfg, closing: *g}
}

// localConfig adapts a database opened in-process, whose times in text are in zone: a
// ReadOnly transaction begins through beginLocal, and every time.Time argument is bound in
// UTC (see Open).
func localConfig(zone textZone) sqladapter.Config {
	cfg := sqladapter.Config{Dialect: sqlgen.SQLite, Normalize: normalizeError, Args: bindTimes, HoldsTime: holdsTime, TextTime: zone.read, Native: sqladapter.KeepMarks, Ended: txEnded, Volatile: inMemory}
	cfg.Begin = func(ctx context.Context, src sqladapter.TxBeginner, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
		return beginLocal(ctx, src, cfg, opts)
	}
	return cfg
}

// inMemory reports whether the main database of sc has no file, or that can't be told.
// SQLite drops such a database with its last connection. The one of Open(ctx, ":memory:")
// has a file, in the VFS of its handle, which keeps it.
func inMemory(ctx context.Context, sc *sql.Conn) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var file sql.NullString
	err := sc.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file)
	return err != nil || file.String == ""
}

// txEnded reports whether tx has no transaction anymore: SQLite rolls one back itself
// when a write in it is interrupted, or fails under ON CONFLICT ROLLBACK. Only then can
// another one begin, which holds no lock before it ends again.
func txEnded(ctx context.Context, tx *sql.Tx) bool {
	if _, err := tx.ExecContext(ctx, "BEGIN"); err != nil {
		return false
	}
	_, _ = tx.ExecContext(ctx, "ROLLBACK")
	return true
}

// bindTimes binds every time.Time in UTC, and a wall clock (a value of a field
// with a tz option) as text without a zone: the driver would write one into it. For a field
// declared DATE it binds the date alone.
func bindTimes(args []any) []any {
	return sqladapter.UTCTimes(sqladapter.WallClockText(sqladapter.DateText(args)))
}

// holdsTime reports whether SQLite can store t as text that reads back and sorts as a time:
// with a year of four digits.
func holdsTime(t time.Time, _ typedarg.Arg) bool {
	year := t.UTC().Year()
	return year >= 0 && year <= 9999
}

// beginLocal begins a transaction on src, the pool or a pinned connection. A
// ReadOnly transaction refuses writes (see beginReadOnly); on the pool it holds
// one connection until it ends.
func beginLocal(ctx context.Context, src sqladapter.TxBeginner, cfg sqladapter.Config, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	if !opts.ReadOnly {
		return sqladapter.BeginTx(ctx, src, cfg, opts)
	}
	switch s := src.(type) {
	case *sql.Conn:
		return beginReadOnly(ctx, s, cfg, opts, false)
	case *sql.DB:
		sc, err := s.Conn(ctx)
		if err != nil {
			return nil, cfg.Normalize(err)
		}
		return beginReadOnly(ctx, sc, cfg, opts, true)
	default:
		return nil, fmt.Errorf("sqlite: read-only transaction on %T", src)
	}
}

// Close drains the pool and releases any gosqlite VFS handles. It is safe for
// concurrent use. Once it has succeeded, a further Close returns
// nil; one that failed because the VFS was in use retries.
func (c *conn) Close() error {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	return c.closing.Close()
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
	sqliteConstraintTrigger    = 1811
	sqliteBusySnapshot         = 517

	sqliteError    = 1
	sqliteBusy     = 5
	sqliteLocked   = 6
	sqliteReadOnly = 8
	sqliteAuth     = 23
)

// sentinelByExtendedCode maps an extended result code to its liteorm sentinel.
// It is consulted before the primary code: SQLITE_BUSY_SNAPSHOT is a BUSY, but it
// reports a snapshot conflict that only a retry of the whole transaction
// resolves, not a lock wait.
var sentinelByExtendedCode = map[int]error{
	sqliteConstraintUnique:     liteorm.ErrUnique,
	sqliteConstraintPrimaryKey: liteorm.ErrUnique,
	sqliteConstraintRowid:      liteorm.ErrUnique,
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
	sqliteReadOnly: liteorm.ErrReadOnly,   // a query-only connection or a read-only file
	sqliteAuth:     liteorm.ErrPermission, // the connection's authorizer refused the statement
}

// isRestrict reports whether err, the error of a trigger, is that of a foreign key with ON
// DELETE or ON UPDATE RESTRICT, which SQLite makes a trigger of its own of. Only the message
// tells it from another one's RAISE.
func isRestrict(err error) bool {
	if err == nil {
		return false
	}
	const msg = "FOREIGN KEY constraint failed"
	got := strings.TrimSuffix(err.Error(), fmt.Sprintf(" (%d)", sqliteConstraintTrigger))
	return got == msg || got == "constraint failed: "+msg
}

// isAddedCheck reports whether err, a general error, is that of an ALTER TABLE which adds a
// column whose CHECK the rows of the table break. It has no code of its own.
func isAddedCheck(err error) bool {
	return err != nil && strings.HasSuffix(strings.TrimSuffix(err.Error(), fmt.Sprintf(" (%d)", sqliteError)), ": CHECK constraint failed")
}

// normalizeError maps SQLite constraint/lock errors to liteorm sentinels using
// the driver's EXTENDED result codes (gosqlite's Code() masks to the primary
// code, so ExtendedCode() is required to tell unique/FK/not-null/check apart).
// Dual-wraps so both errors.Is (sentinel) and errors.As (driver error) stay
// reachable.
func normalizeError(err error) error { return normalizeCoded(err, nil) }

// normalizeCoded is normalizeError for an error whose result code is what code, unless nil,
// makes of the one it has and its message.
func normalizeCoded(err error, code func(ext int, msg string) int) error {
	if err == nil {
		return nil
	}
	var ec interface {
		error
		ExtendedCode() int
	}
	var co interface{ Code() int }
	var ext int
	switch {
	case errors.As(err, &ec):
		ext = ec.ExtendedCode()
		if code != nil {
			ext = code(ext, ec.Error())
		}
	case errors.As(err, &co):
		ext = co.Code()
	default:
		return err
	}
	if ext == sqliteConstraintTrigger && isRestrict(ec) {
		return sqlerr.Wrap(liteorm.ErrForeignKey, err)
	}
	if ext == sqliteError && isAddedCheck(ec) {
		return sqlerr.Wrap(liteorm.ErrCheck, err)
	}
	if sentinel, ok := sentinelByExtendedCode[ext]; ok {
		err = sqlerr.Wrap(sentinel, err)
		if ec != nil {
			err = sqlerr.WithViolation(err, violationOf(ext, ec.Error()))
		}
		return err
	}
	return sqlerr.Classify(sentinelByPrimaryCode, ext&0xff, err)
}

// Compile-time checks that the adapter satisfies the core contracts.
var (
	_ liteorm.Querier       = (*conn)(nil)
	_ liteorm.Beginner      = (*conn)(nil)
	_ liteorm.ConnPinner    = (*conn)(nil)
	_ liteorm.StatsProvider = (*conn)(nil)
	_ liteorm.Pinger        = (*conn)(nil)
	_ io.Closer             = (*conn)(nil)
)
