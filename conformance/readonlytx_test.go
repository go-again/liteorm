package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
)

// TestReadOnlyTxAllBackends: a ReadOnly transaction reads but refuses writes on
// every backend that has read-only transactions, and once it ends the database
// accepts writes again. SQL Server has none and refuses to begin one.
func TestReadOnlyTxAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS ro_rows", "CREATE TABLE ro_rows (id INT PRIMARY KEY, n INT NOT NULL)", "INSERT INTO ro_rows (id, n) VALUES (1, 0)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS ro_rows") })

			tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
			if b.name == "mssql" {
				if err == nil {
					_ = tx.Rollback(ctx)
					t.Fatal("a read-only transaction began on SQL Server, want an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if n := queryInt(t, tx, "SELECT n FROM ro_rows WHERE id = 1"); n != 0 {
				t.Errorf("read in a read-only transaction: n = %d, want 0", n)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE ro_rows SET n = 1 WHERE id = 1"); err == nil {
				t.Error("write in a read-only transaction succeeded, want an error")
			}
			_ = tx.Rollback(ctx)
			if _, err := b.db.ExecContext(ctx, "UPDATE ro_rows SET n = 2 WHERE id = 1"); err != nil {
				t.Errorf("write after the read-only transaction: %v", err)
			}
		})
	}
}
