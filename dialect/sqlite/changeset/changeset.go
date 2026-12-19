// Package changeset exposes SQLite's SESSION extension (changesets/patchsets)
// through liteorm's SQLite backend, for audit logs and one-way replication. A
// changeset is a compact binary diff of the rows a set of statements touched; it
// can be captured on one database, inspected, inverted, and applied to another
// with a Go conflict handler.
//
// It is SQLite-specific and capability-gated: every function takes a liteorm
// session opened by liteorm.org/dialect/sqlite, or a remote SQLite session; a
// session on another dialect returns ErrUnsupportedBackend. Capture pins a dedicated
// connection so the recording session and the mutations share one physical
// connection — the mutations passed to Capture MUST run against the session it
// hands back, not the original handle.
package changeset

import (
	"context"
	"database/sql"
	"errors"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
)

// ConflictType describes why applying a change conflicted with the target.
type ConflictType = gosqlite.ConflictType

const (
	ConflictData       = gosqlite.ConflictData
	ConflictNotFound   = gosqlite.ConflictNotFound
	ConflictConflict   = gosqlite.ConflictConflict
	ConflictConstraint = gosqlite.ConflictConstraint
	ConflictForeignKey = gosqlite.ConflictForeignKey
)

// ConflictAction is a conflict handler's verdict for one conflicting change.
type ConflictAction = gosqlite.ConflictAction

const (
	Omit    = gosqlite.ChangesetOmit    // skip this change
	Replace = gosqlite.ChangesetReplace // overwrite the target row
	Abort   = gosqlite.ChangesetAbort   // abort the whole apply
)

// Capture records every change fn makes to the listed tables and returns the
// serialized changeset. Pass no tables to record every table that has a primary
// key. fn's mutations must run against the session Capture provides (a pinned
// connection); changes made through any other handle are not recorded. Use plain
// SQL and repo writes on that session — the lob and changeset subpackage helpers
// do not operate on the pinned capture handle (this holds for local and remote
// sessions alike).
func Capture(ctx context.Context, sess liteorm.Session, tables []string, fn func(ctx context.Context, s liteorm.Session) error) ([]byte, error) {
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
	defer func() { _ = release() }()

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

// WithConflictHandler resolves each conflicting change. With no handler, any
// conflict aborts the apply.
func WithConflictHandler(h func(ConflictType) ConflictAction) ApplyOption {
	return gosqlite.WithConflictHandler(h)
}

// WithTableFilter restricts which tables a changeset is applied to.
func WithTableFilter(f func(table string) bool) ApplyOption {
	return gosqlite.WithTableFilter(f)
}

// Apply applies a changeset to sess's database on a dedicated connection. On a
// remote (quicSQL) session it applies server-side; conflict handlers and table
// filters are not supported remotely (they would run client-side against a
// server connection), so passing opts to a remote Apply is an error.
func Apply(ctx context.Context, sess liteorm.Session, cs []byte, opts ...ApplyOption) error {
	db, remote, err := remoteOf(sess)
	if err != nil {
		return err
	}
	if remote {
		if len(opts) > 0 {
			return errors.New("liteorm/changeset: remote Apply does not support conflict handlers or table filters")
		}
		return withRemote(ctx, db, func(rc changesetConn) error { return rc.ApplyChangeset(ctx, cs) })
	}
	_, gc, release, err := sqlite.Pin(ctx, sess)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	return gc.ApplyChangeset(cs, opts...)
}

// Invert reverses a changeset: applying the result undoes the original (an undo
// log). The session connection is only needed to reach the extension.
func Invert(ctx context.Context, sess liteorm.Session, cs []byte) ([]byte, error) {
	db, remote, err := remoteOf(sess)
	if err != nil {
		return nil, err
	}
	if remote {
		var out []byte
		err := withRemote(ctx, db, func(rc changesetConn) error {
			b, e := rc.InvertChangeset(ctx, cs)
			out = b
			return e
		})
		return out, err
	}
	_, gc, release, err := sqlite.Pin(ctx, sess)
	if err != nil {
		return nil, err
	}
	defer func() { _ = release() }()
	return gc.InvertChangeset(cs)
}

// Concat concatenates two changesets into one, as if the second were recorded
// immediately after the first.
func Concat(ctx context.Context, sess liteorm.Session, a, b []byte) ([]byte, error) {
	db, remote, err := remoteOf(sess)
	if err != nil {
		return nil, err
	}
	if remote {
		var out []byte
		err := withRemote(ctx, db, func(rc changesetConn) error {
			r, e := rc.ConcatChangesets(ctx, a, b)
			out = r
			return e
		})
		return out, err
	}
	_, gc, release, err := sqlite.Pin(ctx, sess)
	if err != nil {
		return nil, err
	}
	defer func() { _ = release() }()
	return gc.ConcatChangesets(a, b)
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

// ErrUnsupportedBackend is returned when the session is not a SQLite database:
// changesets are a feature of the SQLite SESSION extension, so a session on
// Postgres, MySQL or SQL Server is refused before any statement runs.
var ErrUnsupportedBackend = errors.New("liteorm/changeset: session is not a SQLite database")

var errRemoteUnsupported = errors.New("liteorm/changeset: the underlying driver does not support changesets over the wire")

// remoteOf selects the path for sess. A database opened in-process by
// dialect/sqlite is local (false). Any other database/sql-backed SQLite session —
// a remote quicSQL handle — runs the operation on the server (true). A session on
// another dialect returns ErrUnsupportedBackend.
func remoteOf(sess liteorm.Session) (*sql.DB, bool, error) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false, ErrUnsupportedBackend
	}
	db, ok := sqlite.RawDB(sess)
	return db, ok, nil
}

// withRemote runs fn against the changeset-capable driver conn of a fresh pooled
// connection.
func withRemote(ctx context.Context, db *sql.DB, fn func(changesetConn) error) error {
	return sqlite.WithRemoteConn(ctx, db, errRemoteUnsupported, fn)
}

// observeOptions carries the session's logger, WithSQLArgs setting and observers
// onto the WrapConn-bound capture handle, so statements fn runs during a remote
// capture are logged and observed the same way as on the source DB (matching how
// Pin propagates them on the local path).
func observeOptions(sess liteorm.Session) []liteorm.Option {
	db, ok := sess.(*liteorm.DB)
	if !ok {
		return nil
	}
	return []liteorm.Option{
		liteorm.WithLogger(db.Logger()),
		liteorm.WithSQLArgs(db.LogArgs()),
		liteorm.WithObserver(db.Observers()...),
	}
}

// captureRemote pins one connection, starts a server-side SESSION capture on it,
// runs fn against a liteorm handle bound to that same connection (so fn's writes
// ride the pinned stream the SESSION records), then fetches the changeset.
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
	// End the server-side SESSION even if fn panics, so a capture never leaks onto
	// the pooled connection. Surface EndCapture's own error only if the capture
	// otherwise succeeded.
	defer func() {
		endErr := conn.Raw(func(dc any) error { return dc.(captureConn).EndCapture(ctx) })
		if err == nil {
			err = endErr
		}
	}()

	if ferr := fn(ctx, sqlite.WrapConn(conn, opts...)); ferr != nil {
		return nil, ferr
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
