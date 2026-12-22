package liteorm_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	liteorm "liteorm.org"
)

// db is an open database. It comes from a backend's Open, such as
// sqlite.Open(ctx, "app.db") or postgres.Open(ctx, dsn).
var db *liteorm.DB

// Transaction commits when the function returns nil and rolls back when it
// returns an error or panics.
func ExampleTransaction() {
	ctx := context.Background()
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET balance = balance - ? WHERE id = ?", 100, 1); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE accounts SET balance = balance + ? WHERE id = ?", 100, 2)
		return err
	})
	if err != nil {
		fmt.Println("transfer failed:", err)
	}
}

// TransactionRetry runs the function again, on a fresh transaction, after a
// serialization failure, a deadlock or a lock timeout.
func ExampleTransactionRetry() {
	ctx := context.Background()
	policy := liteorm.RetryPolicy{
		Max:     5,
		Backoff: func(attempt int) time.Duration { return time.Duration(attempt) * 10 * time.Millisecond },
	}
	err := liteorm.TransactionRetry(ctx, db, policy, func(tx *liteorm.BoundTx) error {
		_, err := tx.ExecContext(ctx, "UPDATE counters SET n = n + 1 WHERE name = ?", "visits")
		return err
	})
	if err != nil {
		fmt.Println("increment failed:", err)
	}
}

// slowStatements logs each statement that takes at least threshold.
type slowStatements struct{ threshold time.Duration }

func (slowStatements) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	return ctx
}

func (s slowStatements) AfterQuery(ctx context.Context, ev *liteorm.QueryEvent) {
	if ev.Duration >= s.threshold {
		slog.WarnContext(ctx, "slow statement", "sql", ev.SQL, "dur", ev.Duration, "err", ev.Err)
	}
}

// An Observer sees every statement of the database it is registered on. Pass
// it to a backend's Open, e.g.
// sqlite.Open(ctx, "app.db", liteorm.WithObserver(slowStatements{100 * time.Millisecond})).
func ExampleObserver() {
	opt := liteorm.WithObserver(slowStatements{threshold: 100 * time.Millisecond})
	_ = opt // an argument of the backend's Open
}

// The error predicates see through wrapping, and every backend reports its
// constraint and not-found errors as the same sentinels.
func Example_errors() {
	err := fmt.Errorf("load user 7: %w", liteorm.ErrNoRows)
	fmt.Println(liteorm.IsNoRows(err), errors.Is(err, sql.ErrNoRows))

	err = fmt.Errorf("create user: %w", liteorm.ErrUnique)
	fmt.Println(liteorm.IsUniqueViolation(err), liteorm.IsRetryable(err))

	// A feature a backend lacks reports ErrUnsupported.
	fmt.Println(errors.Is(liteorm.ErrNoTransactions, liteorm.ErrUnsupported))
	// Output:
	// true true
	// true false
	// true
}

func ExampleQueryOp() {
	fmt.Println(liteorm.OpQuery, liteorm.OpQuery.Message())
	fmt.Println(liteorm.OpExec, liteorm.OpExec.Message())
	// Output:
	// query liteorm.query
	// exec liteorm.exec
}
