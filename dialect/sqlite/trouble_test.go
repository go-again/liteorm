package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type troubleRow struct {
	ID   int64  `orm:"id,pk"`
	Name string `orm:"name,unique"`
	N    int64  `orm:"n,notnull"`
	Pad  string `orm:"pad"`
}

func (troubleRow) TableName() string { return "trouble_rows" }

var troubleN = query.Col[int64]("n")

func troubleNames(t *testing.T, db *liteorm.DB) string {
	t.Helper()
	names, err := query.Pluck(context.Background(), query.Select[troubleRow](db).OrderBy(query.Asc(query.Col[int64]("id"))), query.Col[string]("name"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(names, " ")
}

// TestFullDatabase: a write that finds no room leaves nothing of itself, in its own
// transaction or in a nested one, and the database works again once there is room.
func TestFullDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "full.db")
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[troubleRow](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = sqlite.Open(ctx, "file:"+path+"?_pragma=max_page_count(40)", liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 2})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	big := func(names ...string) []*troubleRow {
		out := make([]*troubleRow, len(names))
		for i, n := range names {
			out[i] = &troubleRow{Name: n, Pad: strings.Repeat("x", 60000)}
		}
		return out
	}
	full := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "full") || liteorm.IsRetryable(err) {
			t.Errorf("%s: %v, want the error of a full database", what, err)
		}
	}
	repo := orm.NewRepo[troubleRow](db)
	vs := big("a", "b", "c", "d", "e")
	full("CreateMany", repo.CreateMany(ctx, vs, 1))
	if vs[0].ID != 0 {
		t.Errorf("a struct has the key %d of a row that isn't there", vs[0].ID)
	}
	if got := troubleNames(t, db); got != "" {
		t.Errorf("after CreateMany: %s", got)
	}
	full("InsertMany", query.NewRepo[troubleRow](db).InsertMany(ctx, []troubleRow{*big("a")[0], *big("b")[0], *big("c")[0], *big("d")[0]}))
	err = liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		if err := orm.NewRepo[troubleRow](tx).Create(ctx, &troubleRow{Name: "before"}); err != nil {
			return err
		}
		full("a nested transaction", liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
			return orm.NewRepo[troubleRow](sp).CreateMany(ctx, big("a", "b", "c", "d", "e"), 1)
		}))
		return orm.NewRepo[troubleRow](tx).Create(ctx, &troubleRow{Name: "after"})
	})
	got := troubleNames(t, db)
	if err != nil && (!errors.Is(err, liteorm.ErrTransactionLost) || got != "") || err == nil && got != "before after" {
		t.Errorf("the transaction around a write that found no room: %v, and %q is stored", err, got)
	}
	if _, err := db.Exec(ctx, "DELETE FROM trouble_rows"); err != nil {
		t.Errorf("a delete in the full database: %v", err)
	}
	if err := repo.CreateMany(ctx, big("z"), 0); err != nil {
		t.Errorf("once there is room: %v", err)
	}
}

// TestLockedDatabase: while another connection holds the write lock, writes fail with
// liteorm.ErrLockTimeout after the busy timeout, leave nothing, and work once it is free.
func TestLockedDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "locked.db")
	open := func(uri string) *liteorm.DB {
		db, err := sqlite.Open(ctx, uri)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	holder := open(path)
	if err := orm.AutoMigrate[troubleRow](ctx, holder); err != nil {
		t.Fatal(err)
	}
	db := open("file:" + path + "?_pragma=busy_timeout(20)")
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[troubleRow](tx).Create(ctx, &troubleRow{Name: "holder"}); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[troubleRow](db)
	one, many := &troubleRow{Name: "one"}, []*troubleRow{{Name: "x"}, {Name: "y"}}
	attempts := 0
	writes := map[string]func() error{
		"Create":     func() error { return repo.Create(ctx, one) },
		"CreateMany": func() error { return repo.CreateMany(ctx, many, 1) },
		"Exec":       func() error { _, err := db.Exec(ctx, "DELETE FROM trouble_rows"); return err },
		"Begin": func() error {
			tx, err := db.Begin(ctx)
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			return err
		},
		"TransactionRetry": func() error {
			return liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 3, Backoff: func(n int) time.Duration { attempts = n; return 0 }}, func(tx *liteorm.Tx) error {
				return orm.NewRepo[troubleRow](tx).Create(ctx, &troubleRow{Name: "retried"})
			})
		},
	}
	for name, write := range writes {
		if err := write(); !errors.Is(err, liteorm.ErrLockTimeout) {
			t.Errorf("%s while the database is locked: %v", name, err)
		}
	}
	if attempts != 2 || one.ID != 0 || many[0].ID != 0 {
		t.Errorf("waited before %d retries, and the structs have the keys %d and %d", attempts, one.ID, many[0].ID)
	}
	if got := troubleNames(t, db); got != "" { // a reader doesn't wait, nor sees the open work
		t.Errorf("read %q while the database is locked", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(repo.Create(ctx, one), repo.CreateMany(ctx, many, 1)); err != nil {
		t.Errorf("once the lock is free: %v", err)
	}
	if got := troubleNames(t, db); got != "holder one x y" {
		t.Errorf("stored %q", got)
	}
}

const (
	troubleEnv       = "LITEORM_TROUBLE_DB"
	troubleProcesses = 4
	troubleSteps     = 60
)

// TestSeveralProcesses: processes that write one file at once lose no update, store one row
// for a key, and can all migrate it first.
func TestSeveralProcesses(t *testing.T) {
	ctx := context.Background()
	if path := os.Getenv(troubleEnv); path != "" {
		n, _ := strconv.Atoi(os.Getenv(troubleEnv + "_N"))
		if err := troubleProcess(ctx, path, n); err != nil {
			t.Fatal(err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "processes.db")
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	limit, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	done := make(chan error, troubleProcesses)
	for i := range troubleProcesses {
		cmd := exec.CommandContext(limit, self, "-test.run=^TestSeveralProcesses$")
		cmd.Env = append(os.Environ(), troubleEnv+"="+path, fmt.Sprintf("%s_N=%d", troubleEnv, i))
		go func() {
			out, err := cmd.CombinedOutput()
			if err != nil {
				err = fmt.Errorf("%w\n%s", err, out)
			}
			done <- err
		}()
	}
	for range troubleProcesses {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rows, err := orm.NewRepo[troubleRow](db).OrderBy(query.Asc(query.Col[string]("name"))).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const all = troubleProcesses * troubleSteps
	if len(rows) != 2 || rows[0].Name != "counter" || rows[0].N != 2*all || rows[1].Name != "upserted" || rows[1].N != all {
		t.Errorf("rows %+v, want a counter of %d and one of %d", rows, 2*all, all)
	}
}

// troubleProcess is the work of one process of TestSeveralProcesses.
func troubleProcess(ctx context.Context, path string, n int) error {
	if n%2 == 1 {
		path = "file:" + path + "?_pragma=busy_timeout(5000)"
	}
	db, err := sqlite.Open(ctx, path) // one of them switches the new file to WAL
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := orm.AutoMigrate[troubleRow](ctx, db); err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	repo, name := orm.NewRepo[troubleRow](db), query.Col[string]("name")
	if _, err := repo.CreateIfAbsent(ctx, &troubleRow{Name: "counter"}, "name"); err != nil {
		return err
	}
	retry := liteorm.RetryPolicy{MaxAttempts: 50, Backoff: func(int) time.Duration { return time.Duration(n+1) * time.Millisecond }}
	for range troubleSteps {
		if err := liteorm.TransactionRetry(ctx, db, retry, func(tx *liteorm.Tx) error {
			c, err := orm.NewRepo[troubleRow](tx).Filter(name.Eq("counter")).First(ctx)
			if err != nil {
				return err
			}
			c.N++
			return orm.NewRepo[troubleRow](tx).UpdateOnly(ctx, &c, "n")
		}); err != nil {
			return fmt.Errorf("read and write: %w", err)
		}
		if _, err := query.Update[troubleRow](db).Set(troubleN.Inc(1)).Filter(name.Eq("counter")).Exec(ctx); err != nil {
			return fmt.Errorf("Inc: %w", err)
		}
		if err := repo.Upsert(ctx, &troubleRow{Name: "upserted", N: 1}, query.OnConflict("name").Set(troubleN.Inc(1))); err != nil {
			return fmt.Errorf("Upsert: %w", err)
		}
	}
	return nil
}
