package liteorm

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrManagedTransaction is returned by Commit and Rollback on the transaction
// that Transaction or TransactionRetry passes to its callback, and by the helper
// itself when the callback called either and still returned nil. The helper ends
// that transaction: return nil from the callback to commit it, or an error to
// roll it back. A nested transaction the callback begins on it is the
// callback's own to end.
var ErrManagedTransaction = errors.New("liteorm: the callback must not end its transaction: return nil to commit it or an error to roll it back")

// managedTx records whether a Transaction callback tried to end its transaction.
type managedTx struct{ refused bool }

func (m *managedTx) refuse() error {
	m.refused = true
	return ErrManagedTransaction
}

// Transaction runs fn inside a transaction: it begins one on db, calls fn with it, and
// commits when fn returns nil or rolls back when fn returns an error. If fn
// panics or exits its goroutine (runtime.Goexit, as t.FailNow does), the
// transaction is rolled back and the panic or exit continues. It is the
// closure-style transaction helper — the manual Begin/Commit/Rollback dance done
// correctly once, so the common case needs neither a deferred rollback nor an
// explicit commit.
//
// fn must not end tx itself: Commit and Rollback on it do nothing but return
// ErrManagedTransaction, and once fn has called either, the transaction is
// rolled back even if fn returns nil, in which case Transaction returns
// ErrManagedTransaction. fn may begin and end nested transactions on tx.
//
//	err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
//		if err := orm.NewRepo[Account](tx).Update(ctx, &from); err != nil {
//			return err // rolls back
//		}
//		return orm.NewRepo[Account](tx).Update(ctx, &to)
//	})
func Transaction(ctx context.Context, db *DB, fn func(tx *BoundTx) error) error {
	own, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	managed := &managedTx{}
	tx := &BoundTx{handle: own.handle, tx: own.tx, managed: managed}
	// fn may leave without returning: a panic, or runtime.Goexit (t.FailNow in a
	// test). The deferred rollback covers both, so the transaction and its
	// connection are never held past this call; a panic keeps unwinding.
	returned := false
	defer func() {
		if !returned {
			_ = own.Rollback(ctx)
		}
	}()
	err = fn(tx)
	returned = true
	if err == nil && managed.refused {
		err = ErrManagedTransaction
	}
	if err != nil {
		_ = own.Rollback(ctx)
		return err
	}
	return own.Commit(ctx)
}

// RetryPolicy configures TransactionRetry. Max is the maximum number of attempts (a value
// <= 0 is treated as 1, a single attempt). Backoff, when set, returns how long to
// wait before the next attempt, given the 1-based attempt number that just
// failed; a nil Backoff retries immediately.
type RetryPolicy struct {
	// Max is the most attempts made, the first included.
	Max int
	// Backoff returns the wait after the given attempt failed; nil waits not at all.
	Backoff func(attempt int) time.Duration
}

// TransactionRetry runs fn in a transaction like Transaction and retries the
// WHOLE transaction when it fails with a transient, retryable error — a
// deadlock, a serialization failure or a lock wait timeout (IsRetryable),
// normalized identically across every backend, so the same retry loop is
// correct on SQLite, Postgres, MySQL, and SQL Server. Each attempt
// begins a fresh transaction, so fn must be safe to run more than once. A
// non-retryable error, or success, returns immediately; the last error is
// returned once attempts are exhausted. When ctx ends between attempts,
// TransactionRetry stops and returns an error matching both ctx.Err() and the
// last attempt's error.
func TransactionRetry(ctx context.Context, db *DB, p RetryPolicy, fn func(tx *BoundTx) error) error {
	attempts := p.Max
	if attempts <= 0 {
		attempts = 1
	}
	var err error
	for attempt := 1; ; attempt++ {
		err = Transaction(ctx, db, fn)
		if err == nil || !IsRetryable(err) || attempt >= attempts {
			return err
		}
		if p.Backoff != nil {
			timer := time.NewTimer(p.Backoff(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%w; the last attempt failed: %w", ctxErr, err)
		}
	}
}
