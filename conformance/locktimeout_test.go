package conformance_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type ltRow struct {
	ID int64
	N  int64
}

func (ltRow) TableName() string { return "lt_rows" }

// TestLockTimeoutAllBackends: a write that waits on a row another transaction
// holds, past the connection's lock timeout, fails with ErrLockTimeout, which is
// retryable and is not a deadlock. A NOWAIT locking read on a held row fails the
// same way on the backends with row locking.
func TestLockTimeoutAllBackends(t *testing.T) {
	ctx := context.Background()
	// The statements that shorten the lock wait on one connection, and restore it.
	timeouts := map[conformance.BackendID][2]string{
		conformance.BackendSQLite:   {"PRAGMA busy_timeout = 100", "PRAGMA busy_timeout = 5000"},
		conformance.BackendPostgres: {"SET lock_timeout = '200ms'", "RESET lock_timeout"},
		conformance.BackendMySQL:    {"SET SESSION innodb_lock_wait_timeout = 1", "SET SESSION innodb_lock_wait_timeout = DEFAULT"},
		conformance.BackendMariaDB:  {"SET SESSION innodb_lock_wait_timeout = 1", "SET SESSION innodb_lock_wait_timeout = DEFAULT"},
		conformance.BackendMSSQL:    {"SET LOCK_TIMEOUT 200", "SET LOCK_TIMEOUT -1"},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS lt_rows", "CREATE TABLE lt_rows (id INT PRIMARY KEY, n INT NOT NULL)", "INSERT INTO lt_rows (id, n) VALUES (1, 0)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS lt_rows") })

			holder, err := b.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.ExecContext(ctx, "UPDATE lt_rows SET n = 1 WHERE id = 1"); err != nil {
				t.Fatal(err)
			}

			stmts := timeouts[b.id]
			err = b.db.RunPinned(ctx, func(p *liteorm.DB) error {
				if _, err := p.ExecContext(ctx, stmts[0]); err != nil {
					t.Fatal(err)
				}
				defer func() { _, _ = p.ExecContext(ctx, stmts[1]) }()
				_, err := p.ExecContext(ctx, "UPDATE lt_rows SET n = 2 WHERE id = 1")
				return err
			})
			checkLockTimeout(t, "blocked UPDATE", err)

			if b.db.Dialect().Features().Has(dialect.FeatRowLocking) {
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
					_, err := query.Select[ltRow](tx).Where("id = ?", 1).NoWait().All(ctx)
					return err
				})
				checkLockTimeout(t, "NOWAIT read", err)
			}
		})
	}
}

func checkLockTimeout(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case err == nil:
		t.Errorf("%s: succeeded, want a lock timeout", what)
	case !errors.Is(err, liteorm.ErrLockTimeout):
		t.Errorf("%s: err = %v, want ErrLockTimeout", what, err)
	case !liteorm.IsRetryable(err):
		t.Errorf("%s: ErrLockTimeout is not retryable", what)
	case errors.Is(err, liteorm.ErrDeadlock):
		t.Errorf("%s: a lock timeout is also reported as a deadlock: %v", what, err)
	}
}
