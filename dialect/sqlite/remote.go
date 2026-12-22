package sqlite

import (
	"context"
	"database/sql"
	"errors"

	liteorm "liteorm.org"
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
// A remote session has no read-only transactions: BeginTx with
// TxOptions.ReadOnly returns an error (see errRemoteReadOnly). Restrict writes
// with the server's grants instead.
//
// WrapDB does not connect: the first statement reaches the server. The
// returned liteorm.DB owns db: its Close closes the connection pool.
func WrapDB(db *sql.DB, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(sqladapter.NewPool(db, remoteConfig), sqlgen.SQLite, opts...)
}

// errRemoteReadOnly refuses a read-only transaction on a remote session. The
// quicSQL driver begins every transaction read-write, whatever the options say,
// and the local mechanism — making the connection query-only for the
// transaction — would change a pooled connection on the server that a session
// ending abnormally leaves query-only for its next user.
var errRemoteReadOnly = unsupported.Mark(errors.New("sqlite: read-only transactions are not supported on a remote session"))

// remoteConfig adapts a remote session: its transactions begin as database/sql
// ones, after checkRemoteTx, and every time.Time argument is bound in UTC, as
// on a local database.
var remoteConfig = sqladapter.Config{Dialect: sqlgen.SQLite, Normalize: normalizeError, Check: checkRemoteTx, Args: sqladapter.UTCTimes}

// checkRemoteTx refuses transaction options a remote session cannot honour.
func checkRemoteTx(o liteorm.TxOptions) error {
	if o.ReadOnly {
		return errRemoteReadOnly
	}
	return nil
}

// SQLDB returns the underlying *sql.DB of a session opened by WrapDB (or Open
// with a remote DSN) — a remote quicSQL handle — so the SQLite subpackages can reach driver-specific
// capabilities (changeset, blob) via sql.Conn.Raw. It returns false for a local
// gosqlite-backed session (use sqlite.Native for that).
func SQLDB(sess liteorm.Session) (*sql.DB, bool) {
	qp, ok := sess.(interface{ Querier() liteorm.Querier })
	if !ok {
		return nil, false
	}
	return sqladapter.RawDB(qp.Querier())
}

// WithRemoteConn runs fn against the driver conn of a fresh pooled connection from
// a remote (quicSQL) *sql.DB, type-asserting it to the capability interface C. It
// returns notSupported if the driver conn does not implement C. It is the shared
// plumbing the changeset and lob remote backends use to reach the driver's wire
// ops via sql.Conn.Raw, without importing the driver.
func WithRemoteConn[C any](ctx context.Context, db *sql.DB, notSupported error, fn func(C) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return conn.Raw(func(dc any) error {
		c, ok := dc.(C)
		if !ok {
			return notSupported
		}
		return fn(c)
	})
}

// WrapConn adapts a single *sql.Conn as a liteorm.DB pinned to that connection,
// so operations run on exactly that physical connection. It is the remote
// counterpart of PinConn's binding, used to run a caller's function on one
// connection (e.g. changeset capture, where the SESSION and the writes must share
// a connection). The returned DB does not own the *sql.Conn: close the conn
// yourself. opts (e.g. WithLogger / WithLogArgs) configure the bound handle, so the
// caller can inherit the source DB's logging on the pinned connection.
func WrapConn(sc *sql.Conn, opts ...liteorm.Option) *liteorm.DB {
	return liteorm.New(sqladapter.NewConn(sc, remoteConfig), sqlgen.SQLite, opts...)
}
