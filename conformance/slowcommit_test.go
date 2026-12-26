package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
)

type slowCommit struct {
	ID int64 `orm:"id,pk,noauto"`
}

func (slowCommit) TableName() string { return "slow_commits" }

// TestContextEndsDuringCommit: a context that ends while the COMMIT runs doesn't stop it, so
// the call says what became of the work. A deferred trigger makes the COMMIT wait, on the one
// server that has them.
func TestContextEndsDuringCommit(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendPostgres {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				for _, stmt := range []string{"DROP TABLE IF EXISTS slow_commits", "DROP FUNCTION IF EXISTS slow_commit()"} {
					if _, err := b.db.ExecContext(context.Background(), stmt); err != nil {
						t.Error(err)
					}
				}
			}
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[slowCommit](t.Context(), b.db); err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				`CREATE OR REPLACE FUNCTION slow_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
					PERFORM pg_sleep(0.5);
					IF NEW.id < 0 THEN RAISE EXCEPTION 'refused' USING ERRCODE = 'check_violation'; END IF;
					RETURN NULL; END $$`,
				`CREATE CONSTRAINT TRIGGER slow_commit AFTER INSERT ON slow_commits DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION slow_commit()`,
			} {
				if _, err := b.db.ExecContext(t.Context(), stmt); err != nil {
					t.Fatal(err)
				}
			}
			// soon ends its context while the COMMIT waits.
			soon := func(cancel context.CancelFunc) { time.AfterFunc(100*time.Millisecond, cancel) }
			create := func(ctx context.Context, tx *liteorm.BoundTx, id int64) error {
				return orm.NewRepo[slowCommit](tx).Create(ctx, &slowCommit{ID: id})
			}
			transaction := func(ctx context.Context, cancel context.CancelFunc, db liteorm.Transactor, id int64) error {
				return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					defer soon(cancel)
					return create(ctx, tx, id)
				})
			}
			for i, c := range []struct {
				name string
				run  func(ctx context.Context, cancel context.CancelFunc, id int64) error
			}{
				{"Transaction", func(ctx context.Context, cancel context.CancelFunc, id int64) error {
					return transaction(ctx, cancel, b.db, id)
				}},
				{"TransactionRetry", func(ctx context.Context, cancel context.CancelFunc, id int64) error {
					return liteorm.TransactionRetry(ctx, b.db, liteorm.RetryPolicy{}, func(tx *liteorm.BoundTx) error {
						defer soon(cancel)
						return create(ctx, tx, id)
					})
				}},
				{"Commit", func(ctx context.Context, cancel context.CancelFunc, id int64) error {
					tx, err := b.db.Begin(ctx)
					if err != nil {
						return err
					}
					defer tx.Rollback(context.Background())
					if err := create(ctx, tx, id); err != nil {
						return err
					}
					soon(cancel)
					return tx.Commit(ctx)
				}},
				{"RunPinned", func(ctx context.Context, cancel context.CancelFunc, id int64) error {
					return b.db.RunPinned(t.Context(), func(db *liteorm.DB) error {
						if err := transaction(ctx, cancel, db, id); err != nil {
							return err
						}
						_, err := orm.NewRepo[slowCommit](db).Count(t.Context()) // the connection goes on
						return err
					})
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					stored := func(id int64) bool {
						ok, err := orm.NewRepo[slowCommit](b.db).Where("id = ?", id).Exists(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						return ok
					}
					id := int64(i + 1)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					if err := c.run(ctx, cancel, id); err != nil || !stored(id) {
						t.Errorf("the commit: %v, stored %t", err, stored(id))
					}
					if ctx.Err() == nil {
						t.Error("the context didn't end during the commit")
					}
					ctx, cancel = context.WithCancel(t.Context())
					defer cancel()
					err := c.run(ctx, cancel, -id)
					if !errors.Is(err, liteorm.ErrCheck) || errors.Is(err, context.Canceled) || stored(-id) {
						t.Errorf("a commit the server refuses: %v, stored %t", err, stored(-id))
					}
				})
			}
		})
	}
}
