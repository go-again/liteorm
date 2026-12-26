package liteorm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrManagedTransaction is returned by Commit and Rollback on the transaction
// that Transaction, TransactionRetry or one of their Value forms passes to its
// callback, and by the helper itself when the callback called either and still
// returned nil. The helper ends that transaction: return nil from the callback to
// commit it, or an error to roll it back. A nested transaction the callback
// begins on it is the callback's own to end. A transaction that other code began returns
// an error that matches it too (see DB.WrapTx).
var ErrManagedTransaction = errors.New("liteorm: the callback must not end its transaction: return nil to commit it or an error to roll it back")

// managedTx marks a transaction that its holder must not end.
type managedTx struct {
	refused bool  // the holder has tried to
	err     error // what it got
}

func (m *managedTx) refuse() error {
	m.refused = true
	return m.err
}

// errNotBegunHere is what Commit and Rollback return on a transaction WrapTx adapted. It
// matches ErrManagedTransaction, whose text is about a callback.
var errNotBegunHere error = notBegunHereError{}

type notBegunHereError struct{}

func (notBegunHereError) Error() string {
	return "liteorm: the transaction was begun by other code: end it there"
}

func (notBegunHereError) Is(target error) bool { return target == ErrManagedTransaction }

// WrapTx returns tx, a transaction of db's backend that other code began and will end, as
// one of db: its statements are run, logged, observed and scanned as those of db are. Use
// the WrapTx function of the backend's package, which takes the driver's transaction and
// is made of this one.
func (db *DB) WrapTx(tx Tx) *BoundTx {
	return &BoundTx{handle: db.handle, tx: tx, managed: &managedTx{err: errNotBegunHere}}
}

// Transactor is a Session that can begin a transaction: a *DB, or a *BoundTx, whose
// nested transactions are savepoints. It is the parameter type of a function that runs
// statements of its own and needs some of them to be one unit, whatever its caller
// passes; Transaction and its siblings take one. A function that begins no transaction
// takes a Session. No other type implements Transactor, but for one that embeds either.
type Transactor interface {
	Session
	// QueryRowContext runs a query that returns at most one row (see
	// DB.QueryRowContext).
	QueryRowContext(ctx context.Context, query string, args ...any) *Row
	// Begin starts a transaction with the default options.
	Begin(ctx context.Context) (*BoundTx, error)
	// BeginTx starts a transaction with opts. On a *BoundTx any option is an
	// error.
	BeginTx(ctx context.Context, opts TxOptions) (*BoundTx, error)
	// nested reports whether a transaction begun here is a savepoint.
	nested() bool
}

func (*DB) nested() bool      { return false }
func (*BoundTx) nested() bool { return true }

var (
	_ Transactor = (*DB)(nil)
	_ Transactor = (*BoundTx)(nil)
)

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
// opts takes at most one TxOptions, as DB.BeginTx takes it.
//
// db may be a transaction itself, so that a function that runs its work in a
// transaction can be called inside another one. fn then runs in a savepoint: an
// error undoes what fn did and leaves the enclosing transaction as it was, and
// what fn did is stored when that one commits. A savepoint takes no options, so
// any other than the zero TxOptions is an error. Return a retryable error (see
// IsRetryable) from the enclosing function too: the database may have ended the
// whole transaction with it. When it has, the error matches ErrTransactionLost, and so
// does that of every later statement on db.
//
//	err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
//		if err := orm.NewRepo[Account](tx).Update(ctx, &from); err != nil {
//			return err // rolls back
//		}
//		return orm.NewRepo[Account](tx).Update(ctx, &to)
//	})
//
// To get a value out of fn, use TransactionValue.
func Transaction(ctx context.Context, db Transactor, fn func(tx *BoundTx) error, opts ...TxOptions) error {
	_, err := TransactionValue(ctx, db, noValue(fn), opts...)
	return err
}

// noValue is fn as the function of a Value form, with nothing to return.
func noValue(fn func(tx *BoundTx) error) func(tx *BoundTx) (struct{}, error) {
	return func(tx *BoundTx) (struct{}, error) { return struct{}{}, fn(tx) }
}

// TransactionValue is Transaction for a function that returns a value: it
// returns fn's value once the transaction has committed, or, nested, once fn's
// work is part of the enclosing transaction. When fn fails, or the
// commit does, the value is the zero R whatever fn returned, since what it
// describes was rolled back.
//
//	order, err := liteorm.TransactionValue(ctx, db, func(tx *liteorm.BoundTx) (Order, error) {
//		o := Order{CustomerID: id}
//		if err := orm.NewRepo[Order](tx).Create(ctx, &o); err != nil {
//			return o, err // rolls back; the caller gets a zero Order
//		}
//		return o, reserveStock(ctx, tx, o)
//	})
func TransactionValue[R any](ctx context.Context, db Transactor, fn func(tx *BoundTx) (R, error), opts ...TxOptions) (R, error) {
	var zero R
	if len(opts) > 1 {
		return zero, fmt.Errorf("liteorm: a transaction takes one TxOptions, not %d", len(opts))
	}
	var own *BoundTx
	var err error
	if len(opts) == 1 {
		own, err = db.BeginTx(ctx, opts[0])
	} else {
		own, err = db.Begin(ctx)
	}
	if err != nil {
		return zero, err
	}
	nested := db.nested()
	managed := &managedTx{err: ErrManagedTransaction}
	tx := &BoundTx{handle: own.handle, tx: own.tx, managed: managed}
	// fn may leave without returning: a panic, or runtime.Goexit (t.FailNow in a
	// test). The deferred rollback covers both, so the transaction and its
	// connection are never held past this call; a panic keeps unwinding.
	returned := false
	defer func() {
		if !returned {
			_ = own.abandon(ctx, nested)
		}
	}()
	v, err := fn(tx)
	returned = true
	if err == nil && managed.refused {
		err = ErrManagedTransaction
	}
	if err == nil && nested {
		// A cancelled context stops the commit of a transaction, not of a savepoint.
		err = ctx.Err()
	}
	if err == nil {
		if err = own.Commit(ctx); err == nil {
			return v, nil
		}
		if !nested {
			return zero, err
		}
	}
	undoErr := own.abandon(ctx, nested)
	switch {
	case undoErr == nil || !nested:
	case errors.Is(undoErr, ErrTransactionLost):
		err = fmt.Errorf("%w; %w", err, undoErr)
	case !errors.Is(undoErr, sql.ErrTxDone):
		// What fn did may still be there for the enclosing transaction to commit.
		err = fmt.Errorf("%w; rolling back to the savepoint failed: %w", err, undoErr)
	}
	return zero, err
}

// abandon rolls t back. A savepoint is rolled back by a statement, which must run
// even when ctx has ended: what is left of the savepoint would be committed with
// the enclosing transaction.
func (t *BoundTx) abandon(ctx context.Context, nested bool) error {
	if nested {
		ctx = context.WithoutCancel(ctx)
	}
	return t.Rollback(ctx)
}

// RetryPolicy configures TransactionRetry and TransactionRetryValue. Max is the
// maximum number of attempts (a value <= 0 is treated as 1, a single attempt). Backoff, when set, returns how long to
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
//
// When db is a transaction itself, fn runs once, in a savepoint, and its error is
// returned whatever p allows. An error worth a retry concerns the whole transaction,
// which the database may have ended with it, so only the function that began that one
// can run it again.
func TransactionRetry(ctx context.Context, db Transactor, p RetryPolicy, fn func(tx *BoundTx) error, opts ...TxOptions) error {
	_, err := TransactionRetryValue(ctx, db, p, noValue(fn), opts...)
	return err
}

// TransactionRetryValue is TransactionRetry for a function that returns a value:
// it returns the value of the attempt that committed, or the zero R with an
// error.
func TransactionRetryValue[R any](ctx context.Context, db Transactor, p RetryPolicy, fn func(tx *BoundTx) (R, error), opts ...TxOptions) (R, error) {
	attempts := p.Max
	if attempts <= 0 || db.nested() {
		attempts = 1
	}
	for attempt := 1; ; attempt++ {
		v, err := TransactionValue(ctx, db, fn, opts...)
		if err == nil || !IsRetryable(err) || attempt >= attempts {
			return v, err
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
			return v, fmt.Errorf("%w; the last attempt failed: %w", ctxErr, err)
		}
	}
}
