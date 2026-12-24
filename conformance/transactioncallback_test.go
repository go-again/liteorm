package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	liteorm "liteorm.org"
)

// TestTransactionCallbackCannotEndIt: a callback that commits or rolls back its
// own transaction gets an error and leaves nothing written; one that ends only a
// nested transaction commits.
func TestTransactionCallbackCannotEndIt(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			insert := func(s liteorm.Session, id int64) error {
				_, err := s.ExecContext(ctx, fmt.Sprintf("INSERT INTO qp_items (id, name, grp) VALUES (%d, 'n', 9)", id))
				return err
			}
			for name, end := range map[string]func(tx *liteorm.BoundTx) error{
				"Commit":   func(tx *liteorm.BoundTx) error { return tx.Commit(ctx) },
				"Rollback": func(tx *liteorm.BoundTx) error { return tx.Rollback(ctx) },
			} {
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
					if err := insert(tx, 10); err != nil {
						return err
					}
					_ = end(tx)
					return nil
				})
				if !errors.Is(err, liteorm.ErrManagedTransaction) {
					t.Errorf("%s in the callback: %v, want ErrManagedTransaction", name, err)
				}
				if n := qpCount(t, b.db); n != 5 {
					t.Errorf("%s in the callback left %d rows, want 5", name, n)
				}
			}
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				sp, err := tx.Begin(ctx)
				if err != nil {
					return err
				}
				if err := insert(sp, 10); err != nil {
					return err
				}
				return sp.Commit(ctx)
			})
			if n := qpCount(t, b.db); err != nil || n != 6 {
				t.Errorf("a nested commit: %d rows, %v; want 6", n, err)
			}
		})
	}
}

// TestTransactionValueAllBackends: a value read in the transaction comes back
// with its commit; with a rollback the caller gets the zero value and nothing is
// written.
func TestTransactionValueAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			failed := errors.New("failed")
			insert := func(id int, end error) func(tx *liteorm.BoundTx) (int, error) {
				return func(tx *liteorm.BoundTx) (int, error) {
					if _, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO qp_items (id, name, grp) VALUES (%d, 'n', 9)", id)); err != nil {
						return 0, err
					}
					var n int
					err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM qp_items").Scan(&n)
					return n, errors.Join(err, end)
				}
			}
			if n, err := liteorm.TransactionValue(ctx, b.db, insert(10, nil)); n != 6 || err != nil {
				t.Errorf("committed: %d, %v; want 6", n, err)
			}
			if n, err := liteorm.TransactionRetryValue(ctx, b.db, liteorm.RetryPolicy{Max: 3}, insert(11, failed)); n != 0 || !errors.Is(err, failed) {
				t.Errorf("rolled back: %d, %v; want 0 and the function's error", n, err)
			}
			if n := qpCount(t, b.db); n != 6 {
				t.Errorf("%d rows, want 6", n)
			}
		})
	}
}
