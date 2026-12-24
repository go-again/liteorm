package liteorm

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

func TestTx_Commit(t *testing.T) {
	fc := &recConn{}
	db := New(fc, sqlgen.SQLite)
	if err := Transaction(context.Background(), db, func(*BoundTx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if fc.committed != 1 || fc.rolledback != 0 {
		t.Fatalf("committed=%d rolledback=%d, want 1/0", fc.committed, fc.rolledback)
	}
}

func TestTx_RollbackOnError(t *testing.T) {
	fc := &recConn{}
	db := New(fc, sqlgen.SQLite)
	boom := errors.New("boom")
	if err := Transaction(context.Background(), db, func(*BoundTx) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if fc.committed != 0 || fc.rolledback != 1 {
		t.Fatalf("committed=%d rolledback=%d, want 0/1", fc.committed, fc.rolledback)
	}
}

func TestTx_RollbackOnPanic(t *testing.T) {
	fc := &recConn{}
	db := New(fc, sqlgen.SQLite)
	defer func() {
		if recover() == nil {
			t.Fatal("Tx must re-panic")
		}
		if fc.rolledback != 1 {
			t.Fatalf("panic must roll back: rolledback=%d", fc.rolledback)
		}
	}()
	_ = Transaction(context.Background(), db, func(*BoundTx) error { panic("kaboom") })
}

func TestTxRetry_RetriesUntilSuccess(t *testing.T) {
	fc := &recConn{}
	db := New(fc, sqlgen.SQLite)
	calls := 0
	err := TransactionRetry(context.Background(), db, RetryPolicy{Max: 5}, func(*BoundTx) error {
		calls++
		if calls < 3 {
			return fmt.Errorf("transient: %w", ErrSerialization)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("fn called %d times, want 3", calls)
	}
	if fc.committed != 1 || fc.rolledback != 2 {
		t.Fatalf("committed=%d rolledback=%d, want 1/2", fc.committed, fc.rolledback)
	}
}

func TestTxRetry_GivesUpAfterMax(t *testing.T) {
	db := New(&recConn{}, sqlgen.SQLite)
	calls := 0
	err := TransactionRetry(context.Background(), db, RetryPolicy{Max: 2}, func(*BoundTx) error {
		calls++
		return fmt.Errorf("deadlock: %w", ErrDeadlock)
	})
	if !IsRetryable(err) {
		t.Fatalf("err = %v, want a retryable error after giving up", err)
	}
	if calls != 2 {
		t.Fatalf("fn called %d times, want 2", calls)
	}
}

func TestTxRetry_RetriesCommitFailure(t *testing.T) {
	// A serialization failure surfaced at COMMIT (the realistic case on
	// Postgres/MySQL) is retryable too: the first commit fails, the retry commits.
	fc := &recConn{commitFailsFor: 1}
	db := New(fc, sqlgen.SQLite)
	calls := 0
	err := TransactionRetry(context.Background(), db, RetryPolicy{Max: 3}, func(*BoundTx) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("err = %v, want nil after retrying a commit-time serialization failure", err)
	}
	if calls != 2 {
		t.Fatalf("fn called %d times, want 2 (one commit failed, one succeeded)", calls)
	}
}

func TestTxRetry_NonRetryableStopsImmediately(t *testing.T) {
	db := New(&recConn{}, sqlgen.SQLite)
	boom := errors.New("boom")
	calls := 0
	err := TransactionRetry(context.Background(), db, RetryPolicy{Max: 5}, func(*BoundTx) error {
		calls++
		return boom
	})
	if !errors.Is(err, boom) || calls != 1 {
		t.Fatalf("err=%v calls=%d, want boom after 1 call", err, calls)
	}
}

func TestTx_RollbackOnGoexit(t *testing.T) {
	fc := &recConn{}
	db := New(fc, sqlgen.SQLite)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Transaction(context.Background(), db, func(*BoundTx) error {
			runtime.Goexit()
			return nil
		})
	}()
	<-done
	if fc.committed != 0 || fc.rolledback != 1 {
		t.Fatalf("Goexit in fn: committed=%d rolledback=%d, want 0/1", fc.committed, fc.rolledback)
	}
}

// TestTransaction_CallbackMustNotEndIt: Commit and Rollback on the callback's
// transaction are refused, and a callback that called either never commits.
func TestTransaction_CallbackMustNotEndIt(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		fn   func(tx *BoundTx) error
		want error
	}{
		"commit, error ignored":    {func(tx *BoundTx) error { _ = tx.Commit(ctx); return nil }, ErrManagedTransaction},
		"commit, error returned":   {func(tx *BoundTx) error { return tx.Commit(ctx) }, ErrManagedTransaction},
		"rollback, error ignored":  {func(tx *BoundTx) error { _ = tx.Rollback(ctx); return nil }, ErrManagedTransaction},
		"deferred rollback":        {func(tx *BoundTx) error { defer func() { _ = tx.Rollback(ctx) }(); return nil }, ErrManagedTransaction},
		"rollback, then own error": {func(tx *BoundTx) error { _ = tx.Rollback(ctx); return boom }, boom},
	} {
		t.Run(name, func(t *testing.T) {
			fc := &recConn{}
			if err := Transaction(ctx, New(fc, sqlgen.SQLite), c.fn); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if fc.committed != 0 || fc.rolledback != 1 {
				t.Errorf("committed=%d rolledback=%d, want 0/1", fc.committed, fc.rolledback)
			}
		})
	}
}

// TestTransaction_CallbackEndsNested: a nested transaction is the callback's own
// to commit or roll back.
func TestTransaction_CallbackEndsNested(t *testing.T) {
	ctx := context.Background()
	fc := &recConn{}
	err := Transaction(ctx, New(fc, sqlgen.SQLite), func(tx *BoundTx) error {
		for _, end := range []func(*BoundTx) error{
			func(sp *BoundTx) error { return sp.Commit(ctx) },
			func(sp *BoundTx) error { return sp.Rollback(ctx) },
		} {
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			if err := end(sp); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if fc.committed != 2 || fc.rolledback != 1 {
		t.Fatalf("committed=%d rolledback=%d, want 2/1", fc.committed, fc.rolledback)
	}
}

// TestTxRetry_ContextEndsBetweenAttempts: the error carries both the context's
// error and the attempt's, with and without a Backoff.
func TestTxRetry_ContextEndsBetweenAttempts(t *testing.T) {
	for name, backoff := range map[string]func(int) time.Duration{
		"during the backoff": func(int) time.Duration { return time.Hour },
		"no backoff":         nil,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			err := TransactionRetry(ctx, New(&recConn{}, sqlgen.SQLite), RetryPolicy{Max: 5, Backoff: backoff}, func(*BoundTx) error {
				calls++
				cancel()
				return fmt.Errorf("transient: %w", ErrDeadlock)
			})
			if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrDeadlock) {
				t.Errorf("err = %v, want it to match both context.Canceled and ErrDeadlock", err)
			}
			if calls != 1 {
				t.Errorf("fn called %d times, want 1", calls)
			}
		})
	}
}

// TestTransactionValue: the function's value comes back with a commit, and the
// zero value with every failure, whatever the function returned beside it.
func TestTransactionValue(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	seven := func(tx *BoundTx) (int, error) { return 7, nil }
	for _, c := range []struct {
		name         string
		conn         *recConn
		fn           func(tx *BoundTx) (int, error)
		want         int
		wantErr      error
		commit, back int
	}{
		{"commit", &recConn{}, seven, 7, nil, 1, 0},
		{"error", &recConn{}, func(*BoundTx) (int, error) { return 7, boom }, 0, boom, 0, 1},
		{"commit fails", &recConn{commitFailsFor: 1}, seven, 0, ErrSerialization, 0, 0},
		{"ended by the function", &recConn{}, func(tx *BoundTx) (int, error) { _ = tx.Commit(ctx); return 7, nil }, 0, ErrManagedTransaction, 0, 1},
	} {
		got, err := TransactionValue(ctx, New(c.conn, sqlgen.SQLite), c.fn)
		if got != c.want || !errors.Is(err, c.wantErr) {
			t.Errorf("%s: %d, %v; want %d, %v", c.name, got, err, c.want, c.wantErr)
		}
		if c.conn.rolledback != c.back || c.name != "commit fails" && c.conn.committed != c.commit {
			t.Errorf("%s: committed=%d rolledback=%d, want %d/%d", c.name, c.conn.committed, c.conn.rolledback, c.commit, c.back)
		}
	}
}

// TestTransactionRetryValue: the value is that of the attempt that committed; once
// the attempts run out, or ctx ends between them, it is zero.
func TestTransactionRetryValue(t *testing.T) {
	calls := 0
	attempt := func(*BoundTx) (int, error) {
		calls++
		if calls < 3 {
			return calls, ErrDeadlock
		}
		return calls, nil
	}
	db := New(&recConn{}, sqlgen.SQLite)
	if got, err := TransactionRetryValue(context.Background(), db, RetryPolicy{Max: 5}, attempt); got != 3 || err != nil {
		t.Errorf("third attempt succeeds: %d, %v; want 3", got, err)
	}
	calls = 0
	if got, err := TransactionRetryValue(context.Background(), db, RetryPolicy{Max: 2}, attempt); got != 0 || !errors.Is(err, ErrDeadlock) || calls != 2 {
		t.Errorf("out of attempts: %d, %v after %d calls; want 0 and the deadlock after 2", got, err, calls)
	}
	calls = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got, err := TransactionRetryValue(ctx, db, RetryPolicy{Max: 5, Backoff: func(int) time.Duration { cancel(); return time.Hour }}, attempt)
	if got != 0 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrDeadlock) || calls != 1 {
		t.Errorf("ctx ends: %d, %v after %d calls; want 0, both errors, 1 call", got, err, calls)
	}
}
