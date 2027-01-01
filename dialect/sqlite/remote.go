package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/internal/remote"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// WrapDB adapts an already-open *sql.DB — typically a connection to a remote
// quicSQL server via the "quicsql" database/sql driver
// (quicsql.net/client/sqldriver) — as a liteorm.DB on the SQLite
// dialect. The full ORM and query builder work over it: statements, transactions
// with SAVEPOINT-nested Begin, schema introspection, and migrations all run as
// SQL on the server, and SQLite constraint violations are normalized to liteorm
// sentinels via the driver's extended result codes.
//
// Most callers do not call WrapDB directly: Open with a quicsql:// DSN does it
// for them. Reach for WrapDB when you built the *sql.DB yourself — in particular
// for mTLS or the ed25519 keyring, which a DSN cannot carry, where you construct
// a *client.Client and hand it to sqldriver.OpenConnectorClient. Over a remote
// handle the SQLite subpackages offer a subset: search.For[T] runs as SQL against
// the vec0/fts5 sidecars on the server (which must have vec0 registered; fts5 is
// built in); changeset Capture/Invert/Concat and Apply without options run
// server-side; and lob transfers whole objects only (WriteFrom/ReadAll/Size/
// Drop). Their other calls — the low-level search handles, Apply with a conflict
// handler or table filter, streaming and enumerating large objects — need a
// database opened with Open/OpenEncrypted/a vault entry point.
//
// A time is stored as the text that a local session gives it, in UTC, so rows written locally
// and through a server compare and match. A *sql.DB of a driver whose database is in this
// process writes times as that driver does. A string that isn't valid UTF-8 would be changed
// on the way to the server, so it is refused with liteorm.ErrInvalidArgument: bind such bytes
// as a []byte.
//
// A remote session has no read-only transactions: BeginTx with
// TxOptions.ReadOnly returns an error that matches liteorm.ErrUnsupported. Restrict writes
// with the server's grants instead. On a *sql.DB whose database is in this process
// they work as on one that Open opened.
//
// WrapDB does not connect: the first statement reaches the server. The
// returned liteorm.DB owns db: its Close closes the connection pool.
func WrapDB(db *sql.DB, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(sqladapter.NewPool(db, remoteConfig()), sqlgen.SQLite, opts...)
}

// errRemoteReadOnly refuses a read-only transaction on a remote session. The
// quicSQL driver begins every transaction read-write, whatever the options say,
// and the local mechanism — making the connection query-only for the
// transaction — would change a pooled connection on the server that a session
// ending abnormally leaves query-only for its next user.
var errRemoteReadOnly = unsupported.Mark(errors.New("sqlite: read-only transactions are not supported on a remote session"))

// remoteConfig returns how to talk to a session of WrapDB or WrapConn: its transactions begin
// as database/sql ones, but for read-only ones, and arguments are stored as on a local database.
func remoteConfig() sqladapter.Config {
	r := new(remoteSession)
	cfg := sqladapter.Config{Dialect: sqlgen.SQLite, Normalize: normalizeRemote, Refuse: r.refuse, Args: r.bind, HoldsTime: holdsTime, HoldsText: r.holdsText, TextTime: textZone{}.read, Native: sqladapter.KeepMarks, Ended: remoteTxEnded, Unanswered: unanswered, Volatile: inMemory}
	cfg.Answered = func(err error) bool { return !r.server() || !unanswered(err) }
	begin := cfg
	cfg.Begin = func(ctx context.Context, src sqladapter.TxBeginner, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
		if err := r.learn(ctx, src); err != nil { // a transaction can't be asked
			return nil, normalizeRemote(err)
		}
		if opts.ReadOnly && r.server() {
			return nil, errRemoteReadOnly
		}
		return beginLocal(ctx, src, begin, opts)
	}
	return cfg
}

// remoteSession is what is known of the database behind a wrapped pool or connection.
type remoteSession struct {
	place atomic.Int32 // one of the constants below
}

// Where the database of a remoteSession is.
const (
	placeUnknown int32 = iota
	placeServer        // behind a quicSQL server
	placeLocal         // in this process: the pool of another driver
)

// learn finds out, once, whether src, a *sql.DB or a *sql.Conn, reaches a server. It runs
// before the first statement and the first transaction, so that what follows can rely on it.
func (r *remoteSession) learn(ctx context.Context, src any) error {
	if r.place.Load() != placeUnknown {
		return nil
	}
	server, err := remote.Server(ctx, src)
	switch {
	case err != nil:
		return err
	case server:
		r.place.Store(placeServer)
	default:
		r.place.Store(placeLocal)
	}
	return nil
}

func (r *remoteSession) server() bool { return r.place.Load() == placeServer }

// bind binds a nil byte slice as NULL, where the quicSQL driver sends an empty blob, and
// times as a local database does. The quicSQL driver would write a time in a form of its own,
// which doesn't sort and equals no time that a local connection wrote, so a server gets the
// text that the driver of a local database makes of it.
func (r *remoteSession) bind(args []any) []any {
	args = bindTimes(sqladapter.NullNilBytes(args))
	if !r.server() {
		return args
	}
	return sqladapter.RewriteTimes(args, func(t time.Time) (any, bool) { return t.Round(0).String(), true })
}

// holdsText reports whether text arrives as it is. What a server gets travels as JSON, which
// has a replacement character for each byte that isn't UTF-8.
func (r *remoteSession) holdsText(text string) bool { return !r.server() || utf8.ValidString(text) }

// normalizeRemote is normalizeError for the errors of a remote session.
func normalizeRemote(err error) error { return normalizeCoded(err, lostCode) }

// lostCode returns the extended result code of an error with the code ext and the message msg.
// In a transaction the quicSQL server names the code, and has no name for most extended ones:
// it sends the primary code instead. The message still has the number, which the server's
// driver puts behind SQLite's own text. Only the codes that LiteORM tells apart and the server
// has no name for are read there, each behind the text SQLite gives it: any other number is
// part of what a trigger raised, whose own code comes after it.
func lostCode(ext int, msg string) int {
	msg = strings.TrimSuffix(msg, " (SQLITE_BUSY)")
	for _, lost := range [...]struct {
		code int
		text string
	}{
		{sqliteBusySnapshot, "database is locked"},
		{sqliteConstraintRowid, "constraint failed: UNIQUE constraint failed: "},
		{sqliteConstraintTrigger, "constraint failed: "},
	} {
		if ext == lost.code&0xff && strings.HasPrefix(msg, lost.text) && strings.HasSuffix(msg, fmt.Sprintf(" (%d)", lost.code)) {
			return lost.code
		}
	}
	return ext
}

// Errors of remoteSession.refuse.
var (
	errRemoteForeignKeys = unsupported.Mark(errors.New("sqlite: PRAGMA foreign_keys can't be turned off on a remote session: outside a transaction the server runs each statement on any of its connections, so the setting would miss the statements after it and stay for other clients; send it, the statements that need it and PRAGMA foreign_keys=ON as the text of one Exec, or as one block of a migration file"))
	errRemoteBegin       = unsupported.Mark(errors.New("sqlite: BEGIN and SAVEPOINT can't be sent as statements of their own on a remote session: outside a transaction the server runs each statement on any of its connections, so the transaction would stay open there and take in what other clients write; use Begin or liteorm.Transaction, or send the whole transaction as the text of one Exec"))
)

// Texts that are one statement, with blanks, comments and semicolons around it.
var (
	foreignKeysOff = loneStatement(`PRAGMA\s+(?:[^\s.;=(]+\s*\.\s*)?["'\x60\[]?foreign_keys["'\x60\]]?\s*[=(]\s*["']?([^\s"');]+)["']?\s*\)?`)
	beginAlone     = loneStatement(`(?:BEGIN(?:\s+(?:DEFERRED|IMMEDIATE|EXCLUSIVE))?(?:\s+TRANSACTION(?:\s+[^\s;]+)?)?|SAVEPOINT\s+[^;]+)`)
)

// loneStatement compiles a pattern that matches a text of nothing but the statement pattern.
func loneStatement(pattern string) *regexp.Regexp {
	const blank = `(?:\s|;|--[^\n]*(?:\n|$)|/\*.*?\*/)*`
	return regexp.MustCompile(`(?is)^` + blank + pattern + blank + `$`)
}

// refuse is the Config.Refuse of a remote session. It refuses a query that does nothing but turn foreign keys off or begin a
// transaction, when src reaches a quicSQL server: a pinned connection of the driver is none
// of the server's, so what it leaves there meets the statements of other clients. A table
// rebuild without the setting would delete the rows that reference the table, and a write in
// a transaction nobody ends is lost although it succeeded.
func (r *remoteSession) refuse(ctx context.Context, src any, query string) error {
	if err := r.learn(ctx, src); err != nil {
		return normalizeRemote(err)
	}
	if !r.server() {
		return nil
	}
	if m := foreignKeysOff.FindStringSubmatch(query); m != nil {
		switch strings.ToLower(m[1]) {
		case "1", "on", "true", "yes":
		default:
			return errRemoteForeignKeys
		}
	} else if beginAlone.MatchString(query) {
		return errRemoteBegin
	}
	return nil
}

// unanswered reports whether err, of a statement in a remote transaction, came without an
// answer of SQLite, whose errors have a result code. The quicSQL driver has no type for the
// others: the context of the statement ended while the server ran it, the network failed, or
// the server has no such transaction anymore.
func unanswered(err error) bool {
	var code interface{ ExtendedCode() int }
	return !errors.As(err, &code) && !errors.Is(err, sql.ErrTxDone) && !errors.Is(err, liteorm.ErrInvalidArgument)
}

// remoteTxEnded reports whether tx has no transaction anymore, or the server doesn't take
// statements for it: after one that got no answer, the driver can't go on with the
// transaction, which the server rolls back when it has been idle for a while.
func remoteTxEnded(ctx context.Context, tx *sql.Tx) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := tx.ExecContext(ctx, "BEGIN"); err != nil {
		return unanswered(err) // SQLite answers that a transaction is open
	}
	_, _ = tx.ExecContext(ctx, "ROLLBACK")
	return true
}

// SQLDB returns the *sql.DB behind a liteorm.Session opened by this package,
// local or remote (quicSQL), for what LiteORM does not wrap: database/sql's own
// API, or the driver through sql.Conn.Raw. The second result is false for a
// session of any other backend, a transaction and a pinned connection. The
// *sql.DB belongs to the liteorm.DB: close the liteorm.DB, not the *sql.DB.
// For a local session, [Native] returns the gosqlite handle around it.
func SQLDB(sess liteorm.Session) (*sql.DB, bool) {
	if gdb, ok := Native(sess); ok {
		return gdb.DB, true
	}
	return remote.DB(sess)
}

// WrapConn adapts a single *sql.Conn as a liteorm.DB pinned to that connection,
// so operations run on exactly that physical connection. It is the remote
// counterpart of PinConn's binding, used to run a caller's function on one
// connection (e.g. changeset capture, where the SESSION and the writes must share
// a connection). The returned DB does not own the *sql.Conn: close the conn
// yourself.
//
// Before you close sc, end every transaction begun on the returned DB and close
// the rows read from it: sql.Conn.Close waits for them, with no timeout. RunPinned
// on the returned DB does that for the work of one function: it closes the rows
// and rolls back the transaction the function left open, returns an error for the
// transaction, and leaves sc open.
//
// opts (e.g. WithLogger / WithLogArgs) configure the bound handle, so the
// caller can inherit the source DB's logging on the pinned connection.
func WrapConn(sc *sql.Conn, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(sqladapter.NewConn(sc, remoteConfig()), sqlgen.SQLite, opts...)
}
