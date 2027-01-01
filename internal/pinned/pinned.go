// Package pinned tracks what a callback running on one pinned connection
// (liteorm.DB.RunPinned) opens on it, so the connection can be released as soon
// as the callback returns, whatever the callback left open.
package pinned

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	liteorm "liteorm.org"
)

// ErrReleased is returned for the use of a pinned connection after its callback
// has returned. It wraps sql.ErrConnDone.
var ErrReleased = fmt.Errorf("liteorm: the pinned connection was released when RunPinned returned: %w", sql.ErrConnDone)

// errOpenTx reports a transaction its callback did not finish.
var errOpenTx = errors.New("liteorm: the RunPinned callback returned without ending a transaction it began, which was rolled back")

// discard marks an error for Discarded. It reads as the error it wraps.
type discard struct{ error }

func (d discard) Unwrap() error { return d.error }

// Discard returns err, not nil, marked as one that leaves its connection in an unknown
// state. When a RunPinned callback returns it, or an error that wraps it, the connection
// is closed instead of going back to the pool.
func Discard(err error) error { return discard{err} }

// Discarded reports whether err is or wraps an error from Discard.
func Discarded(err error) bool {
	_, ok := errors.AsType[discard](err)
	return ok
}

// releaseTimeout bounds the statement that releases a lock.
const releaseTimeout = 10 * time.Second

// errUnreleased ends a RunPinned whose lock could not be released.
var errUnreleased = errors.New("liteorm: the connection still holds a lock")

// Holding runs fn with a handle bound to one connection of db, on which take takes a lock
// of the connection and the statement release gives it up, even when ctx has ended. A
// connection that may hold the lock still, because take or the release failed, is closed
// instead of going back to the pool, where it would keep every other session waiting. A
// failed release is no error: what fn did stays done. take returns false to run nothing.
func Holding(ctx context.Context, db *liteorm.DB, release string, take func(*liteorm.DB) (bool, error), fn func(*liteorm.DB) error) error {
	var result error
	err := db.RunPinned(ctx, func(conn *liteorm.DB) error {
		ok, err := take(conn)
		if err != nil {
			return Discard(err)
		}
		if !ok {
			return nil
		}
		released := false
		func() {
			defer func() { released = Release(ctx, conn, release) == nil }()
			result = fn(conn)
		}()
		if !released {
			return Discard(errUnreleased)
		}
		return result
	})
	if errors.Is(err, errUnreleased) {
		return result
	}
	return err
}

// HoldingTx is Holding for the connection of the transaction tx, whose lock outlives it. A
// transaction rolls back by itself when the context it began with ends, and its connection is
// back in the pool then, so it is told to run release before it ends, until that is done.
func HoldingTx(ctx context.Context, tx *liteorm.Tx, release string, take, fn func() error) error {
	done := func() {}
	if t, ok := Unwrap(tx.Querier()).(interface {
		BeforeEnd(stmt string) (done func())
	}); ok {
		done = t.BeforeEnd(release)
	}
	defer func() {
		if Release(ctx, tx, release) == nil {
			done()
		}
	}()
	if err := take(); err != nil {
		return err
	}
	return fn()
}

// Release runs the statement release on sess, even when ctx has ended, and once more when
// it fails, as it does when an observer ends its context.
func Release(ctx context.Context, sess liteorm.Session, release string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	_, err := sess.Exec(ctx, release)
	if err != nil {
		_, err = sess.Exec(ctx, release)
	}
	return err
}

// endTimeout bounds the rollback of the transactions a callback left open.
const endTimeout = 5 * time.Second

// Scope holds the rows and transactions open on one pinned connection. A nil
// *Scope tracks nothing. It is safe for concurrent use.
type Scope struct {
	mu    sync.Mutex
	ended bool
	rows  map[*rows]struct{}
	txs   map[*tx]struct{}
}

// NewScope returns an empty Scope.
func NewScope() *Scope {
	return &Scope{rows: map[*rows]struct{}{}, txs: map[*tx]struct{}{}}
}

// Check returns ErrReleased once End has been called.
func (s *Scope) Check() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return ErrReleased
	}
	return nil
}

// Rows tracks r until it is closed. After End it closes r and returns
// ErrReleased.
func (s *Scope) Rows(r liteorm.Rows) (liteorm.Rows, error) {
	if s == nil {
		return r, nil
	}
	t := &rows{Rows: r, scope: s}
	if !s.track(func() { s.rows[t] = struct{}{} }) {
		_ = r.Close()
		return nil, ErrReleased
	}
	return t, nil
}

// Tx tracks t until it is committed or rolled back. After End it rolls t back
// and returns ErrReleased.
func (s *Scope) Tx(ctx context.Context, t liteorm.BackendTx) (liteorm.BackendTx, error) {
	if s == nil {
		return t, nil
	}
	tt := &tx{BackendTx: t, scope: s}
	if !s.track(func() { s.txs[tt] = struct{}{} }) {
		_ = t.Rollback(context.WithoutCancel(ctx))
		return nil, ErrReleased
	}
	return tt, nil
}

// track runs add under the lock and reports true, or reports false once the
// Scope has ended.
func (s *Scope) track(add func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false
	}
	add()
	return true
}

// End closes the rows still open and rolls back the transactions still open,
// even when ctx is done, and makes every later use of the Scope return
// ErrReleased. It returns an error when it rolled a transaction back, whose
// writes are lost.
func (s *Scope) End(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.ended = true
	openRows, openTxs := s.rows, s.txs
	s.rows, s.txs = nil, nil
	s.mu.Unlock()

	// Rows first: a driver that streams a result cannot roll back while the
	// connection is still sending it.
	for r := range openRows {
		_ = r.Rows.Close()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	var err error
	for t := range openTxs {
		if rerr := t.BackendTx.Rollback(ctx); !errors.Is(rerr, sql.ErrTxDone) {
			err = errOpenTx
		}
	}
	return err
}

// rows is a tracked cursor.
type rows struct {
	liteorm.Rows
	scope *Scope
}

func (r *rows) Close() error {
	r.scope.mu.Lock()
	delete(r.scope.rows, r)
	r.scope.mu.Unlock()
	return r.Rows.Close()
}

// tx is a tracked transaction. It stays tracked when Commit or Rollback fails,
// since the transaction may still be open.
type tx struct {
	liteorm.BackendTx
	scope *Scope
}

func (t *tx) Commit(ctx context.Context) error   { return t.end(t.BackendTx.Commit(ctx)) }
func (t *tx) Rollback(ctx context.Context) error { return t.end(t.BackendTx.Rollback(ctx)) }

func (t *tx) end(err error) error {
	if err == nil {
		t.scope.mu.Lock()
		delete(t.scope.txs, t)
		t.scope.mu.Unlock()
	}
	return err
}

// Inner returns the transaction t tracks.
func (t *tx) Inner() liteorm.BackendTx { return t.BackendTx }

// Unwrap returns the transaction in q: q, or what it holds when it is of a type that
// adds something to another transaction, which has an Inner method.
func Unwrap(q liteorm.Querier) liteorm.Querier {
	for {
		w, ok := q.(interface{ Inner() liteorm.BackendTx })
		if !ok {
			return q
		}
		q = w.Inner()
	}
}

// Pooled reports whether a pooler sits between the pinned connection q and the server, so
// that statements on q may run on several connections of the server. A backend that can tell
// has a method Pooled; false is also the answer of one that can't.
func Pooled(ctx context.Context, q liteorm.Querier) (bool, error) {
	p, ok := q.(interface {
		Pooled(ctx context.Context) (bool, error)
	})
	if !ok {
		return false, nil
	}
	return p.Pooled(ctx)
}
