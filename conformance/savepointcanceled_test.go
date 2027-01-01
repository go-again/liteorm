package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestSavepointCommitAfterCancel: when the context of a transaction has ended and it was rolled
// back, the Commit of a savepoint in it says that the context ended, also where the database
// has no statement for that Commit to send.
func TestSavepointCommitAfterCancel(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tx, err := b.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			gone := false
			for range 1000 { // the rollback runs on a goroutine of its own
				if _, err := tx.Exec(context.Background(), "SELECT 1"); err != nil {
					gone = true
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !gone {
				t.Fatal("the transaction goes on after its context ended")
			}
			if err := sp.Commit(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("Commit of the savepoint: %v, want one that matches context.Canceled", err)
			}
			_ = tx.Rollback(context.Background())
		})
	}
}
