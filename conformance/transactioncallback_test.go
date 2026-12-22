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
