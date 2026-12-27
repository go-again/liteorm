package conformance_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rowLockJob struct{ ID, Grp int64 }

func (rowLockJob) TableName() string { return "row_lock_jobs" }

// TestRowLockContentionAllBackends: while a transaction holds a row with
// ForUpdate, on every backend with row locks another one that asks for the row
// waits until the first ends, skips the row with SkipLocked and fails at once with
// NoWait; it can't update the row, and the rows next to it stay free. Exists takes
// the same locks as a read of the row, and a terminal that can't take one is an error.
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
			t.Cleanup(func() { _, _ = b.db.Exec(ctx, "DROP TABLE IF EXISTS row_lock_jobs") })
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
				if _, err := holder.Exec(ctx, "UPDATE row_lock_jobs SET grp = 7 WHERE id = 1"); err != nil {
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
				t.Cleanup(func() { canceledUpdateGone(t, b.db) }) // after the rollbacks
				holder := begin(t)
				ids(t, job(holder, 1).ForShare())
				if got := ids(t, job(begin(t), 1).ForShare().NoWait()); len(got) != 1 {
					t.Errorf("a second shared lock = %v, want row 1", got)
				}
				write, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
				if _, err := begin(t).Exec(write, "UPDATE row_lock_jobs SET grp = 9 WHERE id = 1"); err == nil {
					t.Error("a share-locked row was updated by another transaction")
				}
			})
			t.Run("exists", func(t *testing.T) { existsLocks(t, b.db, begin, job) })
			t.Run("aggregates", func(t *testing.T) {
				tx := begin(t)
				for name, run := range map[string]func(q *query.SelectBuilder[rowLockJob]) error{
					"Count":    func(q *query.SelectBuilder[rowLockJob]) error { _, err := q.Count(ctx); return err },
					"Sum":      func(q *query.SelectBuilder[rowLockJob]) error { _, err := query.Sum(ctx, q, id); return err },
					"Avg":      func(q *query.SelectBuilder[rowLockJob]) error { _, err := query.Avg(ctx, q, id); return err },
					"Min":      func(q *query.SelectBuilder[rowLockJob]) error { _, err := query.Min(ctx, q, id); return err },
					"Max":      func(q *query.SelectBuilder[rowLockJob]) error { _, err := query.Max(ctx, q, id); return err },
					"CountCol": func(q *query.SelectBuilder[rowLockJob]) error { _, err := query.CountCol(ctx, q, id); return err },
				} {
					for lock, q := range map[string]*query.SelectBuilder[rowLockJob]{
						"ForUpdate": job(tx, 1).ForUpdate(), "ForShare": job(tx, 1).ForShare(),
						"SkipLocked": job(tx, 1).SkipLocked(), "NoWait": job(tx, 1).NoWait(),
					} {
						if err := run(q); err == nil || !strings.Contains(err.Error(), "cannot lock the rows it reads") {
							t.Errorf("%s with %s = %v, want an error about the lock", name, lock, err)
						}
					}
				}
				if n, err := job(tx, 1).Count(ctx); err != nil || n != 1 {
					t.Errorf("Count without a lock, in the same transaction = %d, %v", n, err)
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

// existsLocks checks that Exists with a lock holds the row it reports, seen from a
// second transaction.
func existsLocks(t *testing.T, db *liteorm.DB, begin func(*testing.T) *liteorm.BoundTx, job func(liteorm.Session, int64) *query.SelectBuilder[rowLockJob]) {
	ctx := context.Background()
	id, grp := query.Col[int64]("id"), query.Col[int64]("grp")
	feats := db.Dialect().Features()
	// locked reports whether another transaction finds row n locked for update.
	locked := func(t *testing.T, n int64) bool {
		t.Helper()
		_, err := job(begin(t), n).NoWait().All(ctx)
		if err != nil && !errors.Is(err, liteorm.ErrLockTimeout) {
			t.Fatal(err)
		}
		return err != nil
	}
	for name, q := range map[string]func(sess liteorm.Session) *query.SelectBuilder[rowLockJob]{
		"plain": func(s liteorm.Session) *query.SelectBuilder[rowLockJob] { return job(s, 1).ForUpdate() },
		"paged": func(s liteorm.Session) *query.SelectBuilder[rowLockJob] {
			return job(s, 1).OrderBy(query.Asc(grp)).Offset(3).ForUpdate()
		},
		"no wait":  func(s liteorm.Session) *query.SelectBuilder[rowLockJob] { return job(s, 1).NoWait() },
		"distinct": func(s liteorm.Session) *query.SelectBuilder[rowLockJob] { return job(s, 1).Distinct().ForUpdate() },
		"subquery": func(s liteorm.Session) *query.SelectBuilder[rowLockJob] {
			return query.FromSubquery[rowLockJob](s, "j", job(s, 1).ForUpdate())
		},
		"compound": func(s liteorm.Session) *query.SelectBuilder[rowLockJob] {
			return job(s, 1).UnionAll(job(s, 9)).ForUpdate()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { canceledUpdateGone(t, db) }) // after the rollbacks
			holder := begin(t)
			got, err := q(holder).Exists(ctx)
			if name == "compound" && !feats.Has(dialect.FeatCompoundRowLock) {
				if !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("Exists of a locked compound = %v, want ErrUnsupported", err)
				}
				return
			}
			if err != nil || !got {
				t.Fatalf("Exists = %v, %v; want true", got, err)
			}
			if !locked(t, 1) {
				t.Error("the row Exists found is free")
			}
			if locked(t, 2) {
				t.Error("the row next to it is locked")
			}
			write, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			if _, err := begin(t).Exec(write, "UPDATE row_lock_jobs SET grp = grp + 1 WHERE id = 1"); err == nil {
				t.Error("the row Exists found was updated by another transaction")
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			// This waits, since the canceled UPDATE may hold the row for a moment.
			after, cancelAfter := context.WithTimeout(ctx, 10*time.Second)
			defer cancelAfter()
			if _, err := job(begin(t), 1).ForUpdate().All(after); err != nil {
				t.Errorf("the row after the transaction = %v", err)
			}
		})
	}
	t.Run("shared", func(t *testing.T) {
		t.Cleanup(func() { canceledUpdateGone(t, db) }) // after the rollbacks
		got, err := orm.NewRepo[rowLockJob](begin(t)).Filter(id.Eq(1)).Scopes(func(q *query.SelectBuilder[rowLockJob]) *query.SelectBuilder[rowLockJob] { return q.ForShare() }).Exists(ctx)
		if err != nil || !got {
			t.Fatalf("Exists = %v, %v; want true", got, err)
		}
		if got, err := job(begin(t), 1).ForShare().NoWait().Exists(ctx); err != nil || !got {
			t.Errorf("a second shared lock = %v, %v; want true", got, err)
		}
		write, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if _, err := begin(t).Exec(write, "UPDATE row_lock_jobs SET grp = 9 WHERE id = 1"); err == nil {
			t.Error("a share-locked row was updated by another transaction")
		}
	})
	t.Run("held elsewhere", func(t *testing.T) {
		if _, err := job(begin(t), 1).ForUpdate().Exists(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := job(begin(t), 1).NoWait().Exists(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
			t.Errorf("NoWait on a locked row = %v, want ErrLockTimeout", err)
		}
		if got, err := job(begin(t), 1).SkipLocked().Exists(ctx); err != nil || got {
			t.Errorf("SkipLocked on a locked row = %v, %v; want false", got, err)
		}
		if got, err := job(begin(t), 1).Exists(ctx); err != nil || !got {
			t.Errorf("Exists without a lock on a locked row = %v, %v; want true", got, err)
		}
	})
	t.Run("no row", func(t *testing.T) {
		if got, err := job(begin(t), 9).ForUpdate().Exists(ctx); err != nil || got {
			t.Errorf("Exists = %v, %v; want false", got, err)
		}
	})
}

// canceledUpdateGone waits until the server has no UPDATE of the table left. Postgres, MySQL
// and MariaDB can go on with one whose caller has given up, which then takes the row as soon
// as nobody else holds it, until its transaction is rolled back.
func canceledUpdateGone(t *testing.T, db *liteorm.DB) {
	t.Helper()
	running := map[string]string{
		"postgres": "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state <> 'idle' AND query LIKE 'UPDATE row_lock_jobs%'",
		"mysql":    "SELECT count(*) FROM information_schema.processlist WHERE db = DATABASE() AND info LIKE 'UPDATE row_lock_jobs%'",
	}[db.Dialect().Name()]
	if running == "" {
		return
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var n int
		if err := db.QueryRow(context.Background(), running).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d canceled statements are still running", n)
		}
	}
	if db.Dialect().Name() == "mysql" { // the statement has ended, its transaction maybe not yet
		if _, err := db.Exec(context.Background(), "UPDATE row_lock_jobs SET grp = grp WHERE id > 0"); err != nil {
			t.Fatal(err)
		}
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
