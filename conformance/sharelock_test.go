package conformance_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type shareRow struct{ ID, N int64 }

func (shareRow) TableName() string { return "share_rows" }

// TestShareLockAllBackends: on every backend with row locks, rows read with
// ForShare can be share-locked by another transaction but not locked for update,
// alone and in every arm of a compound where the dialect locks one, and the wait
// policies apply to a shared lock as they do to FOR UPDATE. Where a lock is a
// table hint, a shared lock and one for update are granted together, and only a
// write to the row waits.
func TestShareLockAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			feats := b.db.Dialect().Features()
			if !feats.Has(dialect.FeatRowLocking) {
				t.Skip("no row locks")
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS share_rows",
				"CREATE TABLE share_rows (id INTEGER NOT NULL PRIMARY KEY, n INTEGER NOT NULL)",
				"INSERT INTO share_rows (id, n) VALUES (1, 1), (2, 2), (3, 3)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS share_rows") })
			if feats.Has(dialect.FeatRowLockHint) {
				sharedLocksGrantUpdateLocks(t, b.db)
				return
			}
			skips := feats.Has(dialect.FeatSkipLocked)
			id := query.Col[int64]("id")
			row := func(sess liteorm.Session, n int64) *query.SelectBuilder[shareRow] {
				return query.Select[shareRow](sess).Filter(id.Eq(n))
			}
			begin := func(t *testing.T) liteorm.Session {
				t.Helper()
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}

			t.Run("select", func(t *testing.T) {
				holder, other := begin(t), begin(t)
				if got, err := row(holder, 1).ForShare().All(ctx); err != nil || len(got) != 1 {
					t.Fatalf("ForShare = %v, %v; want row 1", got, err)
				}
				if got, err := row(other, 1).ForShare().NoWait().All(ctx); err != nil || len(got) != 1 {
					t.Errorf("a second shared lock = %v, %v; want row 1", got, err)
				}
				if skips {
					if got, err := query.Select[shareRow](other).ForUpdate().SkipLocked().OrderBy(query.Asc(id)).All(ctx); err != nil || len(got) != 2 || got[0].ID != 2 {
						t.Errorf("ForUpdate().SkipLocked() = %v, %v; want rows 2 and 3", got, err)
					}
				}
				if _, err := row(begin(t), 1).ForUpdate().NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
					t.Errorf("ForUpdate of a share-locked row = %v, want ErrLockTimeout", err)
				}
			})
			t.Run("wait policies", func(t *testing.T) {
				if _, err := row(begin(t), 1).ForUpdate().All(ctx); err != nil {
					t.Fatal(err)
				}
				if skips {
					if got, err := query.Select[shareRow](begin(t)).ForShare().SkipLocked().All(ctx); err != nil || len(got) != 2 {
						t.Errorf("ForShare().SkipLocked() = %v, %v; want rows 2 and 3", got, err)
					}
				}
				if _, err := row(begin(t), 1).ForShare().NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
					t.Errorf("ForShare().NoWait() of a locked row = %v, want ErrLockTimeout", err)
				}
			})
			t.Run("compound", func(t *testing.T) {
				if !feats.Has(dialect.FeatCompoundRowLock) {
					t.Skip("no row lock on a compound")
				}
				holder := begin(t)
				if got, err := row(holder, 1).Union(row(holder, 2)).ForShare().All(ctx); err != nil || len(got) != 2 {
					t.Fatalf("compound ForShare = %v, %v; want rows 1 and 2", got, err)
				}
				if !skips {
					return
				}
				if got, err := query.Select[shareRow](begin(t)).ForUpdate().SkipLocked().All(ctx); err != nil || len(got) != 1 || got[0].ID != 3 {
					t.Errorf("rows free to lock = %v, %v; want row 3", got, err)
				}
			})
		})
	}
}

// sharedLocksGrantUpdateLocks checks on share_rows, which holds rows 1 to 3, that
// a row locked with ForShare can be locked with ForUpdate and the other way round,
// in every arm of a compound too, that no other transaction can write a row held
// by either, and that both skip a row another transaction has written.
func sharedLocksGrantUpdateLocks(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	id := query.Col[int64]("id")
	sel := func(sess liteorm.Session, n int64) *query.SelectBuilder[shareRow] {
		return query.Select[shareRow](sess).Filter(id.Eq(n))
	}
	for name, lock := range map[string]func(*query.SelectBuilder[shareRow]) *query.SelectBuilder[shareRow]{
		"ForShare":  (*query.SelectBuilder[shareRow]).ForShare,
		"ForUpdate": (*query.SelectBuilder[shareRow]).ForUpdate,
	} {
		t.Run(name, func(t *testing.T) {
			begin := func() *liteorm.BoundTx {
				tx, err := db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			holder := begin()
			if got, err := lock(sel(holder, 1).Union(sel(holder, 2))).All(ctx); err != nil || len(got) != 2 {
				t.Fatalf("compound lock = %v, %v; want rows 1 and 2", got, err)
			}
			for n, locked := range map[int64]bool{1: true, 2: true, 3: false} {
				tx := begin()
				if got, err := sel(tx, n).ForShare().NoWait().All(ctx); err != nil || len(got) != 1 {
					t.Errorf("ForShare of row %d = %v, %v; want the row", n, got, err)
				}
				_ = tx.Rollback(ctx)
				tx = begin()
				execTx(t, tx, "SET LOCK_TIMEOUT 200")
				_, err := tx.ExecContext(ctx, "UPDATE share_rows SET n = n + 1 WHERE id = "+strconv.FormatInt(n, 10))
				execTx(t, tx, "SET LOCK_TIMEOUT -1")
				_ = tx.Rollback(ctx)
				if errors.Is(err, liteorm.ErrLockTimeout) != locked || err != nil && !locked {
					t.Errorf("an UPDATE of row %d = %v, want it blocked = %v", n, err, locked)
				}
			}
			_ = holder.Rollback(ctx)

			writer := begin()
			execTx(t, writer, "UPDATE share_rows SET n = n + 1 WHERE id = 1")
			if got, err := lock(query.Select[shareRow](begin())).SkipLocked().OrderBy(query.Asc(id)).All(ctx); err != nil || len(got) != 2 || got[0].ID != 2 {
				t.Errorf("SkipLocked past a written row = %v, %v; want rows 2 and 3", got, err)
			}
		})
	}
}

func execTx(t *testing.T, tx *liteorm.BoundTx, stmt string) {
	t.Helper()
	if _, err := tx.ExecContext(context.Background(), stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// TestRetryAfterConcurrentUpdate: a transaction that reads a row, and updates it
// after another transaction changed it, completes under TransactionRetry with
// neither update lost, whether the server applies its update to the new version
// or refuses it as a conflict.
func TestRetryAfterConcurrentUpdate(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatRowLocking) {
				t.Skip("a reader blocks the concurrent writer")
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS share_rows",
				"CREATE TABLE share_rows (id INTEGER NOT NULL PRIMARY KEY, n INTEGER NOT NULL)",
				"INSERT INTO share_rows (id, n) VALUES (1, 0)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS share_rows") })
			const increment = "UPDATE share_rows SET n = n + 1 WHERE id = 1"
			attempts := 0
			err := liteorm.TransactionRetry(ctx, b.db, liteorm.RetryPolicy{Max: 3}, func(tx *liteorm.BoundTx) error {
				attempts++
				if _, err := query.Select[shareRow](tx).All(ctx); err != nil {
					return err
				}
				if attempts == 1 {
					if _, err := b.db.ExecContext(ctx, increment); err != nil {
						return err
					}
				}
				_, err := tx.ExecContext(ctx, increment)
				return err
			})
			if err != nil {
				t.Fatalf("after %d attempts: %v", attempts, err)
			}
			if n := queryInt(t, b.db, "SELECT n FROM share_rows WHERE id = 1"); n != 2 {
				t.Errorf("n = %d after two increments, want 2", n)
			}
		})
	}
}
