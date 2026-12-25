// Package changeset exposes SQLite's SESSION extension (changesets/patchsets)
// through liteorm's SQLite backend, for audit logs and one-way replication. A
// changeset is a compact binary diff of the rows a set of statements touched; it
// can be captured on one database, inspected, inverted, and applied to another
// with a Go conflict handler.
//
// It is SQLite-specific and capability-gated: every function takes a liteorm
// session opened by liteorm.org/dialect/sqlite, or a remote SQLite session; a
// session on another dialect returns [sqlite.ErrUnsupportedBackend]. Capture
// pins a dedicated connection so the recording session and the mutations share
// one physical connection — the mutations passed to Capture MUST run against
// the session it hands back, not the original handle.
package changeset

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remote"
	"liteorm.org/internal/sqlgen"
)

// ConflictType says why applying one change of a changeset conflicted with the
// target database. A conflict handler receives it and returns a ConflictAction.
type ConflictType int

const (
	// ConflictData: an UPDATE or DELETE found the row by its primary key, but the
	// row's current values differ from the ones the change expects.
	ConflictData ConflictType = iota
	// ConflictNotFound: an UPDATE or DELETE found no row with the change's
	// primary key.
	ConflictNotFound
	// ConflictRowExists: an INSERT found a row with the change's primary key
	// already present.
	ConflictRowExists
	// ConflictConstraint: applying the change violated a UNIQUE, NOT NULL or
	// CHECK constraint.
	ConflictConstraint
	// ConflictForeignKey: once every change was applied, foreign-key violations
	// remain. ActionOmit keeps the applied changes despite them; any other
	// action rolls the apply back.
	ConflictForeignKey
)

// conflictTypeNames are the types' tokens, indexed by type.
var conflictTypeNames = []string{"data", "not-found", "row-exists", "constraint", "foreign-key"}

// String returns the type's token: "data", "not-found", "row-exists",
// "constraint" or "foreign-key"; a value outside the set renders as
// "ConflictType(n)".
func (t ConflictType) String() string {
	if t >= 0 && int(t) < len(conflictTypeNames) {
		return conflictTypeNames[t]
	}
	return "ConflictType(" + strconv.Itoa(int(t)) + ")"
}

// conflictTypes maps the driver's conflict types to this package's.
var conflictTypes = map[gosqlite.ConflictType]ConflictType{
	gosqlite.ConflictData:       ConflictData,
	gosqlite.ConflictNotFound:   ConflictNotFound,
	gosqlite.ConflictConflict:   ConflictRowExists,
	gosqlite.ConflictConstraint: ConflictConstraint,
	gosqlite.ConflictForeignKey: ConflictForeignKey,
}

// ConflictAction is a conflict handler's verdict on one conflicting change.
type ConflictAction int

const (
	// ActionOmit skips the conflicting change, and the apply continues.
	ActionOmit ConflictAction = iota
	// ActionReplace writes the change over the conflicting row. It is valid only
	// for ConflictData and ConflictRowExists; for any other conflict type the
	// apply fails.
	ActionReplace
	// ActionAbort stops the apply and rolls back every change it made; Apply
	// returns an error.
	ActionAbort
)

// conflictActionNames are the actions' tokens, indexed by action.
var conflictActionNames = []string{"omit", "replace", "abort"}

// String returns the action's token: "omit", "replace" or "abort"; a value
// outside the set renders as "ConflictAction(n)".
func (a ConflictAction) String() string {
	if a >= 0 && int(a) < len(conflictActionNames) {
		return conflictActionNames[a]
	}
	return "ConflictAction(" + strconv.Itoa(int(a)) + ")"
}

// driverAction converts a to the driver's action. A value outside the set
// aborts, so a handler bug never silently skips or overwrites a change.
func (a ConflictAction) driverAction() gosqlite.ConflictAction {
	switch a {
	case ActionOmit:
		return gosqlite.ChangesetOmit
	case ActionReplace:
		return gosqlite.ChangesetReplace
	default:
		return gosqlite.ChangesetAbort
	}
}

// Capture records every change fn makes to the listed tables and returns the
// serialized changeset. Pass no tables to record every table that has a primary
// key. fn's mutations must run against the session Capture provides (a pinned
// connection); changes made through any other handle are not recorded. Use plain
// SQL and repo writes on that session — the lob and changeset subpackage helpers
// do not operate on the pinned capture handle (this holds for local and remote
// sessions alike).
//
// fn ends the transactions it begins. One it left open is rolled back, and Capture
// then returns an error and no changeset; rows it left open are closed. Using the
// session after fn has returned is an error wrapping sql.ErrConnDone.
func Capture(ctx context.Context, sess liteorm.Session, tables []string, fn func(ctx context.Context, s liteorm.Session) error) (cs []byte, err error) {
	db, remote, err := remoteOf(sess)
	if err != nil {
		return nil, err
	}
	if remote { // remote quicSQL session
		return captureRemote(ctx, db, tables, fn, observeOptions(sess)...)
	}
	bound, gc, release, err := sqlite.Pin(ctx, sess)
	if err != nil {
		return nil, err
	}
	defer func() {
		// The changeset holds the changes of a transaction release rolled back.
		if rerr := release(); err == nil && rerr != nil {
			cs, err = nil, rerr
		}
	}()

	s, err := gc.CreateSession("main")
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	if len(tables) == 0 {
		if err := s.Attach(""); err != nil { // all primary-keyed tables
			return nil, err
		}
	} else {
		for _, tbl := range tables {
			if err := s.Attach(tbl); err != nil {
				return nil, err
			}
		}
	}

	if err := fn(ctx, bound); err != nil {
		return nil, err
	}
	return s.Changeset()
}

// ApplyOption configures Apply (e.g. WithConflictHandler, WithTableFilter).
type ApplyOption = gosqlite.ApplyOption

// WithConflictHandler resolves each conflicting change with h. With no handler,
// any conflict aborts the apply. A conflict of a type this package does not
// know aborts without calling h.
func WithConflictHandler(h func(ConflictType) ConflictAction) ApplyOption {
	return gosqlite.WithConflictHandler(func(t gosqlite.ConflictType) gosqlite.ConflictAction {
		ct, ok := conflictTypes[t]
		if !ok {
			return gosqlite.ChangesetAbort
		}
		return h(ct).driverAction()
	})
}

// WithTableFilter restricts which tables a changeset is applied to.
func WithTableFilter(f func(table string) bool) ApplyOption {
	return gosqlite.WithTableFilter(f)
}

// Apply applies a changeset to sess's database on a dedicated connection. On a
// remote (quicSQL) session it applies server-side; conflict handlers and table
// filters are not supported remotely (they would run client-side against a
// server connection), so passing opts to a remote Apply returns an error
// wrapping [sqlite.ErrUnsupportedBackend].
func Apply(ctx context.Context, sess liteorm.Session, cs []byte, opts ...ApplyOption) error {
	if _, remote, err := remoteOf(sess); err == nil && remote && len(opts) > 0 {
		return fmt.Errorf("%w: remote Apply does not support conflict handlers or table filters", sqlite.ErrUnsupportedBackend)
	}
	_, err := onChangeset(ctx, sess,
		func(rc changesetConn) (struct{}, error) { return struct{}{}, rc.ApplyChangeset(ctx, cs) },
		func(gc *gosqlite.Conn) (struct{}, error) { return struct{}{}, gc.ApplyChangeset(cs, opts...) })
	return err
}

// Invert reverses a changeset: applying the result undoes the original (an undo
// log). The session connection is only needed to reach the extension.
func Invert(ctx context.Context, sess liteorm.Session, cs []byte) ([]byte, error) {
	return onChangeset(ctx, sess,
		func(rc changesetConn) ([]byte, error) { return rc.InvertChangeset(ctx, cs) },
		func(gc *gosqlite.Conn) ([]byte, error) { return gc.InvertChangeset(cs) })
}

// Concat concatenates two changesets into one, as if the second were recorded
// immediately after the first.
func Concat(ctx context.Context, sess liteorm.Session, a, b []byte) ([]byte, error) {
	return onChangeset(ctx, sess,
		func(rc changesetConn) ([]byte, error) { return rc.ConcatChangesets(ctx, a, b) },
		func(gc *gosqlite.Conn) ([]byte, error) { return gc.ConcatChangesets(a, b) })
}

// onChangeset runs one changeset operation on the path sess selects: remote on
// the changeset-capable driver conn of a remote session's pooled connection, or
// local on a connection pinned from an in-process database.
func onChangeset[R any](ctx context.Context, sess liteorm.Session, remote func(changesetConn) (R, error), local func(*gosqlite.Conn) (R, error)) (R, error) {
	var out R
	db, isRemote, err := remoteOf(sess)
	if err != nil {
		return out, err
	}
	if isRemote {
		err := withRemote(ctx, db, func(rc changesetConn) error {
			var e error
			out, e = remote(rc)
			return e
		})
		return out, err
	}
	_, gc, release, err := sqlite.Pin(ctx, sess)
	if err != nil {
		return out, err
	}
	defer func() { _ = release() }()
	return local(gc)
}

// --- remote (quicSQL) path ---
//
// A remote session has no local *gosqlite.Conn, so changeset operations run on
// the server. The quicSQL driver conn (reached via sql.Conn.Raw) implements these
// structural interfaces; this package never imports the driver.

type changesetConn interface {
	ApplyChangeset(ctx context.Context, cs []byte) error
	InvertChangeset(ctx context.Context, cs []byte) ([]byte, error)
	ConcatChangesets(ctx context.Context, a, b []byte) ([]byte, error)
}

type captureConn interface {
	StartCapture(ctx context.Context, tables []string) error
	CaptureChangeset(ctx context.Context) ([]byte, error)
	EndCapture(ctx context.Context) error
}

// errRemoteUnsupported reports a remote session whose driver cannot run
// changesets over the wire.
var errRemoteUnsupported = fmt.Errorf("%w: the driver does not support changesets over the wire", sqlite.ErrUnsupportedBackend)

// remoteOf selects the path for sess. A database opened in-process by
// dialect/sqlite is local (false). Any other database/sql-backed SQLite session —
// a remote quicSQL handle — runs the operation on the server (true). A session on
// another dialect returns sqlite.ErrUnsupportedBackend.
func remoteOf(sess liteorm.Session) (*sql.DB, bool, error) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false, sqlite.ErrUnsupportedBackend
	}
	db, ok := remote.DB(sess)
	return db, ok, nil
}

// withRemote runs fn against the changeset-capable driver conn of a fresh pooled
// connection.
func withRemote(ctx context.Context, db *sql.DB, fn func(changesetConn) error) error {
	return remote.WithConn(ctx, db, errRemoteUnsupported, fn)
}

// observeOptions carries the session's logger, observers, clock, WithLogArgs,
// WithStrictScan, WithNullAsZero and WithOptionalRowLocks settings onto the
// WrapConn-bound capture handle, so statements fn runs during a remote capture are
// logged, observed and scanned the same way as on the source DB (matching how Pin
// propagates them on the local path).
func observeOptions(sess liteorm.Session) []liteorm.Option {
	db, ok := sess.(*liteorm.DB)
	if !ok {
		return nil
	}
	return []liteorm.Option{
		liteorm.WithLogger(db.Logger()),
		liteorm.WithLogArgs(db.LogArgs()),
		liteorm.WithObserver(db.Observers()...),
		liteorm.WithStrictScan(db.StrictScan()),
		liteorm.WithNullAsZero(db.NullAsZero()),
		liteorm.WithOptionalRowLocks(db.OptionalRowLocks()),
		liteorm.WithClock(db.Now),
	}
}

// errOpenTx reports a transaction the function of a remote capture did not end.
var errOpenTx = errors.New("changeset: the Capture function returned without ending a transaction it began, which was rolled back")

// endCaptureTimeout bounds the EndCapture that closes a remote capture.
const endCaptureTimeout = 5 * time.Second

// captureRemote pins one connection, starts a server-side SESSION capture on it,
// runs fn against a liteorm handle bound to that same connection (so fn's writes
// ride the pinned stream the SESSION records), then fetches the changeset. What fn
// left open is ended before that, because the changeset must not hold the changes
// of a transaction that was rolled back, and conn.Close waits for open work.
func captureRemote(ctx context.Context, db *sql.DB, tables []string, fn func(ctx context.Context, s liteorm.Session) error, opts ...liteorm.Option) (cs []byte, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	if err := conn.Raw(func(dc any) error {
		rc, ok := dc.(captureConn)
		if !ok {
			return errRemoteUnsupported
		}
		return rc.StartCapture(ctx, tables)
	}); err != nil {
		return nil, err
	}
	// End the server-side SESSION even if fn panics or ctx is cancelled (often the
	// very reason the capture is abandoned), so a capture never leaks onto the
	// pooled connection: EndCapture runs on a context detached from ctx's
	// cancellation, bounded by endCaptureTimeout, and if it still fails the
	// connection is discarded instead of returning to the pool. Surface
	// EndCapture's own error only if the capture otherwise succeeded.
	defer func() {
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endCaptureTimeout)
		defer cancel()
		endErr := conn.Raw(func(dc any) error { return dc.(captureConn).EndCapture(ectx) })
		if endErr != nil {
			// A Raw callback returning driver.ErrBadConn makes database/sql close
			// the connection rather than reuse it.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		if err == nil {
			err = endErr
		}
	}()

	var ferr error
	left := sqlite.WrapConn(conn, opts...).RunPinned(ctx, func(s *liteorm.DB) error {
		ferr = fn(ctx, s)
		return nil
	})
	if ferr != nil {
		return nil, ferr
	}
	if left != nil {
		return nil, errOpenTx
	}
	err = conn.Raw(func(dc any) error {
		b, e := dc.(captureConn).CaptureChangeset(ctx) // captureConn asserted in StartCapture above
		cs = b
		return e
	})
	if err != nil {
		return nil, err
	}
	return cs, nil
}
