package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The code up to the line of dashes is in docs/guides/testing.md as it is here.

// failing runs statements on a Querier, but for those that fail returns an error for.
type failing struct {
	liteorm.Querier
	fail func(query string) error
}

func (f failing) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := f.fail(query); err != nil {
		return nil, err
	}
	return f.Querier.Query(ctx, query, args...)
}

func (f failing) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := f.fail(query); err != nil {
		return nil, err
	}
	return f.Querier.Exec(ctx, query, args...)
}

func (f failing) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return f.BeginTx(ctx, liteorm.TxOptions{})
}

func (f failing) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	tx, err := f.Querier.(liteorm.Beginner).BeginTx(ctx, opts)
	return failingTx{failing{tx, f.fail}, tx}, err
}

type failingTx struct {
	failing
	tx liteorm.BackendTx
}

func (t failingTx) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	tx, err := t.tx.Begin(ctx) // a savepoint
	return failingTx{failing{tx, t.fail}, tx}, err
}
func (t failingTx) Commit(ctx context.Context) error   { return t.tx.Commit(ctx) }
func (t failingTx) Rollback(ctx context.Context) error { return t.tx.Rollback(ctx) }

func withFailure(db *liteorm.DB, fail func(query string) error) *liteorm.DB {
	return liteorm.New(failing{db.Querier(), fail}, db.Dialect())
}

// --------------------------------------------------------------------------------------

// TestFailingStatementInGuide: the testing guide has the code above.
func TestFailingStatementInGuide(t *testing.T) {
	src, err := os.ReadFile("failingstatement_test.go")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../docs/guides/testing.md")
	if err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(string(src), "as it is here.\n\n")
	code, _, _ = strings.Cut(code, "\n// -----")
	if code == "" || !strings.Contains(string(guide), "```go\n"+code+"```") {
		t.Error("docs/guides/testing.md doesn't have the code of failingstatement_test.go")
	}
}

type fsUser struct {
	ID    int64  `orm:"id,pk"`
	Email string `orm:"email"`
}

type fsPost struct {
	ID     int64  `orm:"id,pk"`
	UserID int64  `orm:"user_id"`
	Title  string `orm:"title"`
}

func (fsUser) TableName() string { return "fs_users" }
func (fsPost) TableName() string { return "fs_posts" }

// TestFailingStatement: a statement the wrapper is told to fail does, on a database, in a
// transaction and in a savepoint, and everything else works as before.
func TestFailingStatement(t *testing.T) {
	register := func(ctx context.Context, db liteorm.Transactor, title string) error {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
			u := fsUser{Email: "ada@example.com"}
			if err := orm.NewRepo[fsUser](tx).Create(ctx, &u); err != nil {
				return err
			}
			return orm.NewRepo[fsPost](tx).Create(ctx, &fsPost{UserID: u.ID, Title: title})
		})
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			dropTables(t, b.db, "fs_users", "fs_posts")
			t.Cleanup(func() { dropTables(t, b.db, "fs_users", "fs_posts") })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{fsUser{}, fsPost{}}); err != nil {
				t.Fatal(err)
			}
			users := func() int64 {
				t.Helper()
				n, err := query.Select[fsUser](b.db).Count(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}

			broken := errors.New("disk full")
			var left int
			bad := withFailure(b.db, func(query string) error {
				if !strings.Contains(query, "fs_posts") || left == 0 {
					return nil
				}
				left--
				return broken
			})
			left = 1
			if err := register(ctx, bad, "a"); !errors.Is(err, broken) || users() != 0 {
				t.Errorf("registering returned %v and left %d users", err, users())
			}
			if err := register(ctx, bad, "b"); err != nil || users() != 1 {
				t.Errorf("registering again returned %v, and there are %d users", err, users())
			}

			left = 1
			err := liteorm.Transaction(ctx, bad, func(tx *liteorm.Tx) error {
				if err := register(ctx, tx, "c"); !errors.Is(err, broken) {
					t.Errorf("registering in a savepoint returned %v", err)
				}
				return register(ctx, tx, "d")
			})
			if err != nil || users() != 2 {
				t.Errorf("the transaction returned %v, and there are %d users", err, users())
			}

			left = 1
			if _, err := orm.NewRepo[fsPost](bad).Find(ctx); !errors.Is(err, broken) {
				t.Errorf("a read returned %v", err)
			}
			left = 1
			broken = fmt.Errorf("could not serialize: %w", liteorm.ErrSerialization)
			tries := 0
			if err := liteorm.TransactionRetry(ctx, bad, liteorm.RetryPolicy{MaxAttempts: 3}, func(tx *liteorm.Tx) error {
				tries++
				return register(ctx, tx, "e")
			}); err != nil || tries != 2 || users() != 3 {
				t.Errorf("%d tries returned %v, and there are %d users", tries, err, users())
			}
			if err := query.NewRepo[fsPost](bad).InsertMany(ctx, []fsPost{{Title: "f"}, {Title: "g"}}); err != nil {
				t.Error(err)
			}

			// What the guide says is missing.
			if err := bad.RunPinned(ctx, func(*liteorm.DB) error { return nil }); !errors.Is(err, liteorm.ErrNoConnPinning) {
				t.Errorf("RunPinned returned %v", err)
			}
			if err := bad.Ping(ctx); !errors.Is(err, liteorm.ErrNoPing) {
				t.Errorf("Ping returned %v", err)
			}
			if _, ok := bad.Stats(); ok {
				t.Error("there are Stats")
			}
			if err := errors.Join(bad.Close(), b.db.Ping(ctx)); err != nil {
				t.Error(err)
			}
		})
	}
}
