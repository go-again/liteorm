package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type lateCommit struct {
	ID int64 `orm:"id,pk,noauto"`
}

func (lateCommit) TableName() string { return "late_commits" }

// TestCommitAfterContextEnded: a transaction whose context ended before its commit stores
// nothing, and the error is the context's, at whatever moment the driver rolled it back.
func TestCommitAfterContextEnded(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			dropTables(t, b.db, "late_commits")
			t.Cleanup(func() { dropTables(t, b.db, "late_commits") })
			if err := orm.AutoMigrate[lateCommit](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			insert := func(ctx context.Context, sess liteorm.Session) {
				t.Helper()
				if err := orm.NewRepo[lateCommit](sess).Create(ctx, &lateCommit{ID: 1}); err != nil {
					t.Fatal(err)
				}
			}
			for name, opts := range map[string]liteorm.TxOptions{"default": {}, "serializable": {IsoLevel: liteorm.IsoSerializable}} {
				for _, wait := range []time.Duration{0, 20 * time.Millisecond} {
					late, cancel := context.WithCancel(ctx)
					err := liteorm.Transaction(late, b.db, func(tx *liteorm.BoundTx) error {
						insert(late, tx)
						cancel()
						time.Sleep(wait)
						return nil
					}, opts)
					if !errors.Is(err, context.Canceled) {
						t.Errorf("Transaction, %s, %v after the end of its context: %v", name, wait, err)
					}

					late, cancel = context.WithCancel(ctx)
					tx, err := b.db.BeginTx(late, opts)
					if err != nil {
						t.Fatal(err)
					}
					insert(late, tx)
					cancel()
					time.Sleep(wait)
					if err := tx.Commit(late); !errors.Is(err, context.Canceled) {
						t.Errorf("Commit, %s, %v after the end of its context: %v", name, wait, err)
					}
				}
			}
			if n, err := orm.NewRepo[lateCommit](b.db).Count(ctx); err != nil || n != 0 {
				t.Errorf("%d rows are stored, %v", n, err)
			}

			// A transaction that ended before its context did is done, no more.
			late, cancel := context.WithCancel(ctx)
			tx, err := b.db.Begin(late)
			if err != nil {
				t.Fatal(err)
			}
			insert(late, tx)
			if err := tx.Commit(late); err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := tx.Commit(late); !errors.Is(err, sql.ErrTxDone) || errors.Is(err, context.Canceled) {
				t.Errorf("a second Commit: %v", err)
			}
		})
	}
}

// TestPoolAfterCancelledTransaction: a transaction whose context ends in the middle of a
// read gives a connection back to the pool that the next caller can use.
func TestPoolAfterCancelledTransaction(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "late_commits")
			t.Cleanup(func() { dropTables(t, b.db, "late_commits") })
			if err := orm.AutoMigrate[lateCommit](t.Context(), b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[lateCommit](b.db).CreateInBatches(t.Context(), []*lateCommit{{ID: 1}, {ID: 2}, {ID: 3}}, 3); err != nil {
				t.Fatal(err)
			}
			for range 200 {
				ctx, cancel := context.WithCancel(t.Context())
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
					return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error {
						for _, err := range query.Select[lateCommit](tx).Iter(ctx) {
							cancel()
							if err != nil {
								return err
							}
						}
						return nil
					})
				})
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Transaction = %v", err)
				}
				if n, err := orm.NewRepo[lateCommit](b.db).Count(t.Context()); err != nil || n != 3 {
					t.Fatalf("the next statement: %d, %v", n, err)
				}
			}
		})
	}
}

// TestCommitAfterCancelledStatement: the same when the context ends while a statement runs
// and the function goes on after its error, on a server whose driver closes the connection.
// What it still sends fails with the error of the context too.
func TestCommitAfterCancelledStatement(t *testing.T) {
	slow := map[string]string{"postgres": "SELECT pg_sleep(5)", "mysql": "SELECT SLEEP(5)", "mariadb": "SELECT SLEEP(5)", "mssql": "WAITFOR DELAY '00:00:05'"}
	for _, b := range liveBackends(t) {
		stmt := slow[string(b.id)]
		if stmt == "" {
			continue // SQLite has no statement that waits
		}
		t.Run(string(b.id), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if _, err := tx.ExecContext(ctx, stmt); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the statement: %v", err)
				}
				if _, err := tx.ExecContext(ctx, "SELECT 1"); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the next statement: %v", err)
				}
				if _, err := orm.NewRepo[lateCommit](tx).Count(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the next query: %v", err)
				}
				if _, err := tx.Begin(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the next savepoint: %v", err)
				}
				return nil
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Transaction = %v", err)
			}
		})
	}
}
