package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type rowLockJob struct{ ID, Grp int64 }

func (rowLockJob) TableName() string { return "row_lock_jobs" }

// TestRowLockContentionAllBackends: while a transaction holds a row with
// ForUpdate, on every backend with row locks another one that asks for the row
// waits until the first ends, skips the row with SkipLocked and fails at once with
// NoWait; it can't update the row, and the rows next to it stay free.
func TestRowLockContentionAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatRowLocking) {
				if _, err := query.Select[rowLockJob](b.db).ForUpdate().All(ctx); !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("ForUpdate without row locks = %v, want ErrUnsupported", err)
				}
				return
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS row_lock_jobs",
				"CREATE TABLE row_lock_jobs (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL)",
				"INSERT INTO row_lock_jobs (id, grp) VALUES (1, 0), (2, 0), (3, 0)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS row_lock_jobs") })
			id := query.Col[int64]("id")
			begin := func(t *testing.T) *liteorm.BoundTx {
				t.Helper()
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			job := func(sess liteorm.Session, n int64) *query.SelectBuilder[rowLockJob] {
				return query.Select[rowLockJob](sess).Filter(id.Eq(n))
			}
			ids := func(t *testing.T, q *query.SelectBuilder[rowLockJob]) []int64 {
				t.Helper()
				rows, err := q.OrderBy(query.Asc(id)).All(ctx)
				if err != nil {
					t.Fatal(err)
				}
				out := make([]int64, len(rows))
				for i, r := range rows {
					out[i] = r.ID
				}
				return out
			}

			t.Run("wait", func(t *testing.T) {
				holder, waiter := begin(t), begin(t)
				if got := ids(t, job(holder, 1).ForUpdate()); len(got) != 1 {
					t.Fatalf("holder read %v, want row 1", got)
				}
				if got := ids(t, job(waiter, 2).ForUpdate()); len(got) != 1 {
					t.Fatalf("the row next to a locked one = %v, want row 2", got)
				}
				type result struct {
					job rowLockJob
					err error
				}
				done := make(chan result, 1)
				go func() {
					j, err := job(waiter, 1).ForUpdate().First(ctx)
					done <- result{j, err}
				}()
				select {
				case r := <-done:
					t.Fatalf("a second ForUpdate returned %+v while the row was locked", r)
				case <-time.After(300 * time.Millisecond):
				}
				if _, err := holder.ExecContext(ctx, "UPDATE row_lock_jobs SET grp = 7 WHERE id = 1"); err != nil {
					t.Fatal(err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				select {
				case r := <-done:
					// MariaDB refuses the row, which changed after the waiter's snapshot,
					// as a conflict to retry.
					if r.err != nil && !liteorm.IsRetryable(r.err) || r.err == nil && r.job.Grp != 7 {
						t.Errorf("after the wait = %+v, %v; want the committed row", r.job, r.err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the waiting ForUpdate did not return after the holder committed")
				}
			})
			t.Run("skip locked", func(t *testing.T) {
				if !b.db.Dialect().Features().Has(dialect.FeatSkipLocked) {
					t.Skip("no SKIP LOCKED")
				}
				worker := func() []int64 {
					return ids(t, query.Select[rowLockJob](begin(t)).SkipLocked().Limit(1))
				}
				if a, b := worker(), worker(); len(a) != 1 || len(b) != 1 || a[0] == b[0] {
					t.Errorf("two workers claimed jobs %v and %v, want one job each, not the same", a, b)
				}
				if got := ids(t, query.Select[rowLockJob](begin(t)).SkipLocked()); len(got) != 1 || got[0] != 3 {
					t.Errorf("jobs left = %v, want job 3", got)
				}
			})
			t.Run("no wait", func(t *testing.T) {
				holder := begin(t)
				ids(t, job(holder, 1).ForUpdate())
				if _, err := job(begin(t), 1).NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
					t.Errorf("NoWait on a locked row = %v, want ErrLockTimeout", err)
				}
				if got := ids(t, job(begin(t), 1)); len(got) != 1 {
					t.Errorf("a plain read of a locked row = %v, want row 1", got)
				}
			})
			t.Run("shared", func(t *testing.T) {
				holder := begin(t)
				ids(t, job(holder, 1).ForShare())
				if got := ids(t, job(begin(t), 1).ForShare().NoWait()); len(got) != 1 {
					t.Errorf("a second shared lock = %v, want row 1", got)
				}
				write, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
				if _, err := begin(t).ExecContext(write, "UPDATE row_lock_jobs SET grp = 9 WHERE id = 1"); err == nil {
					t.Error("a share-locked row was updated by another transaction")
				}
			})
			t.Run("join", func(t *testing.T) {
				holder := begin(t)
				_, err := query.Select[rowLockJob](holder).Join("JOIN row_lock_jobs o ON o.id = row_lock_jobs.id + 1").
					Where("row_lock_jobs.id = ?", 1).ForUpdate().All(ctx)
				if b.db.Dialect().Features().Has(dialect.FeatRowLockHint) {
					if !errors.Is(err, liteorm.ErrUnsupported) {
						t.Errorf("a lock on a join = %v, want ErrUnsupported", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for n := int64(1); n <= 2; n++ {
					if _, err := job(begin(t), n).NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
						t.Errorf("row %d of a locked join = %v, want ErrLockTimeout", n, err)
					}
				}
			})
		})
	}
}

// TestMSSQLSkipLockedIsolation: SQL Server refuses SkipLocked with an update lock
// under the serializable and snapshot levels, which ends the transaction, and takes
// it under the others; NoWait works under all of them.
func TestMSSQLSkipLockedIsolation(t *testing.T) {
	ctx := context.Background()
	db := openMSSQLSnapshot(t, true)
	execAll(t, db, "CREATE TABLE row_lock_jobs (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL)", "INSERT INTO row_lock_jobs VALUES (1, 0)")
	for level, ok := range map[liteorm.IsoLevel]bool{
		liteorm.IsoReadUncommitted: true, liteorm.IsoReadCommitted: true, liteorm.IsoRepeatableRead: true,
		liteorm.IsoSerializable: false, liteorm.IsoSnapshot: false,
	} {
		read := func(lock func(*query.SelectBuilder[rowLockJob]) *query.SelectBuilder[rowLockJob]) error {
			tx, err := db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = lock(query.Select[rowLockJob](tx)).All(ctx)
			return err
		}
		if err := read((*query.SelectBuilder[rowLockJob]).SkipLocked); (err == nil) != ok {
			t.Errorf("SkipLocked at %s = %v, want success = %v", level, err, ok)
		}
		if err := read((*query.SelectBuilder[rowLockJob]).NoWait); err != nil {
			t.Errorf("NoWait at %s = %v", level, err)
		}
	}
}
