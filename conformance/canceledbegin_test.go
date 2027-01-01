package conformance_test

import (
	"context"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// TestWriteAfterACanceledBegin: when the context of a transaction ends while it begins, on a
// pinned connection, no transaction is left open there. A write that follows on the
// connection is stored or fails.
func TestWriteAfterACanceledBegin(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "begin_writes")
			t.Cleanup(func() { dropTables(t, b.db, "begin_writes") })
			execAll(t, b.db, "CREATE TABLE begin_writes (v INTEGER NOT NULL)")
			stored, begun := int64(0), 0
			for i := range 400 {
				late, cancel := context.WithCancel(ctx)
				err := b.db.RunPinned(ctx, func(conn *liteorm.DB) error {
					time.AfterFunc(time.Duration(i)*time.Microsecond, cancel)
					if tx, err := conn.Begin(late); err == nil {
						begun++
						_ = tx.Rollback(ctx)
					}
					_, err := conn.Exec(ctx, "INSERT INTO begin_writes (v) VALUES (1)")
					return err
				})
				cancel()
				if err == nil {
					stored++
				}
			}
			if n := countRows(t, b.db, "begin_writes"); n != stored {
				t.Errorf("%d rows, and %d writes returned no error (%d transactions began)", n, stored, begun)
			}
		})
	}
}
