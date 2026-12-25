package conformance_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type optLockRow struct {
	Name  string `orm:"name,pk,size:20"`
	Value int64  `orm:"value"`
}

func (optLockRow) TableName() string { return "opt_lock_rows" }

// lockLog keeps the text of every statement.
type lockLog struct {
	mu  sync.Mutex
	sql []string
}

func (l *lockLog) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sql = append(l.sql, ev.SQL)
	return ctx
}

func (l *lockLog) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// take returns the statements since the last call.
func (l *lockLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.sql
	l.sql = nil
	return out
}

func optLockTable(t *testing.T, db *liteorm.DB, names ...string) {
	t.Helper()
	dropTables(t, db, "opt_lock_rows")
	t.Cleanup(func() { dropTables(t, db, "opt_lock_rows") })
	if err := orm.AutoMigrate[optLockRow](t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := orm.NewRepo[optLockRow](db).Create(t.Context(), &optLockRow{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
}

// addOne reads a row under a lock and stores what follows from it.
func addOne(ctx context.Context, db liteorm.Transactor, name string) error {
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		row, err := query.Select[optLockRow](tx).Filter(query.Col[string]("name").Eq(name)).ForUpdate().First(ctx)
		if err != nil {
			return err
		}
		row.Value++
		return orm.NewRepo[optLockRow](tx).Update(ctx, &row)
	})
}

// TestOptionalRowLocks: with WithOptionalRowLocks one code reads a row under a lock and
// writes it, on SQLite and on the servers, and no update is lost. The servers still get
// the lock, and what refuses a lock there refuses it on SQLite.
func TestOptionalRowLocks(t *testing.T) {
	ctx := t.Context()
	var log lockLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "locks.db"), liteorm.WithOptionalRowLocks(true), liteorm.WithObserver(&log)) {
		t.Run(string(b.id), func(t *testing.T) {
			optLockTable(t, b.db, "n", "other")
			has := b.db.Dialect().Features().Has(dialect.FeatRowLocking)
			const workers, each = 8, 20
			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() {
					for range each {
						// InnoDB may refuse one of several waiters as a deadlock or a changed row.
						if err := liteorm.TransactionRetry(ctx, b.db, liteorm.RetryPolicy{Max: 20}, func(tx *liteorm.BoundTx) error {
							return addOne(ctx, tx, "n")
						}); err != nil {
							t.Error(err)
							return
						}
					}
				})
			}
			wg.Wait()
			got, err := orm.NewRepo[optLockRow](b.db).Get(ctx, "n")
			if err != nil || got.Value != workers*each {
				t.Fatalf("after %d additions: %d, %v", workers*each, got.Value, err)
			}

			// In a transaction, a savepoint and through a scope of orm.
			scope := func(q *query.SelectBuilder[optLockRow]) *query.SelectBuilder[optLockRow] { return q.ForUpdate() }
			log.take()
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if _, err := query.Select[optLockRow](tx).ForShare().All(ctx); err != nil {
					return err
				}
				if ok, err := query.Select[optLockRow](tx).ForUpdate().Exists(ctx); err != nil || !ok {
					t.Errorf("Exists: %v, %v", ok, err)
				}
				return liteorm.Transaction(ctx, tx, func(sp *liteorm.BoundTx) error {
					_, err := orm.NewRepo[optLockRow](sp).Scopes(scope).Get(ctx, "n")
					return err
				})
			}); err != nil {
				t.Fatal(err)
			}
			locked := 0
			for _, s := range log.take() {
				if strings.Contains(s, "FOR UPDATE") || strings.Contains(s, "SHARE") || strings.Contains(s, "ROWLOCK") {
					locked++
				}
			}
			if want := map[bool]int{true: 3}[has]; locked != want {
				t.Errorf("%d statements with a lock, want %d", locked, want)
			}

			all := query.Select[optLockRow](b.db)
			if _, err := query.Select[optLockRow](b.db).ForUpdate().Count(ctx); err == nil || errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("Count with a lock: %v", err)
			}
			if _, err := orm.NewRepo[optLockRow](b.db).Scopes(scope).Count(ctx); err == nil || errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("Repo.Count with a lock: %v", err)
			}
			if _, err := all.Union(query.Select[optLockRow](b.db).ForUpdate()).All(ctx); err == nil {
				t.Error("a lock on a Union arm was accepted")
			}
		})
	}
}

// TestOptionalRowLocksSQLite: what the options of a lock mean on SQLite when it is left
// out: the second transaction waits as it begins, and a read outside one sees what
// another transaction is working on.
func TestOptionalRowLocksSQLite(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "wait.db")
	cfg := gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()}
	cfg.Pragmas.BusyTimeout = 200 * time.Millisecond
	db, err := sqlite.OpenConfig(ctx, cfg, liteorm.WithOptionalRowLocks(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	optLockTable(t, db, "a", "b")
	names := func(sess liteorm.Session) []string {
		t.Helper()
		out, err := query.Pluck(ctx, query.Select[optLockRow](sess).SkipLocked().OrderBy(query.Asc(query.Col[string]("name"))), query.Col[string]("name"))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	first, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(first); len(got) != 2 {
		t.Errorf("the first worker read %v", got)
	}
	start := time.Now()
	if _, err := db.Begin(ctx); !errors.Is(err, liteorm.ErrLockTimeout) || time.Since(start) < 150*time.Millisecond {
		t.Errorf("a second transaction began after %v: %v, want ErrLockTimeout after the busy timeout", time.Since(start), err)
	}
	if got := names(db); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("outside a transaction SkipLocked read %v, want every row", got)
	}
	readOnly, err := db.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(readOnly); len(got) != 2 {
		t.Errorf("in a read-only transaction SkipLocked read %v, want every row", got)
	}
	if err := readOnly.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// A transaction that doesn't take the write lock as it begins: another one's change
	// makes its write fail, and isn't overwritten.
	deferred, err := sqlite.Open(ctx, "file:"+path+"?_txlock=deferred", liteorm.WithOptionalRowLocks(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deferred.Close() })
	err = liteorm.Transaction(ctx, deferred, func(tx *liteorm.BoundTx) error {
		row, err := query.Select[optLockRow](tx).Filter(query.Col[string]("name").Eq("a")).ForUpdate().First(ctx)
		if err != nil {
			return err
		}
		if err := addOne(ctx, db, "a"); err != nil {
			t.Errorf("the other transaction: %v", err)
		}
		row.Value += 10
		return orm.NewRepo[optLockRow](tx).Update(ctx, &row)
	})
	if !liteorm.IsRetryable(err) {
		t.Errorf("a write from an old read: %v, want a retryable error", err)
	}
	if got, err := orm.NewRepo[optLockRow](db).Get(ctx, "a"); err != nil || got.Value != 1 {
		t.Errorf("stored %d, %v; want the other transaction's 1", got.Value, err)
	}
}
