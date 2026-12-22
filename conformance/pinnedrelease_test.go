package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// runPinned calls RunPinned and fails the test if it does not return.
func runPinned(t *testing.T, db *liteorm.DB, fn func(*liteorm.DB) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- db.RunPinned(context.Background(), fn) }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("RunPinned did not return")
		return nil
	}
}

// TestRunPinnedReturnsWithWorkLeftOpen: RunPinned returns, and gives its
// connection back, when the callback leaves a transaction or rows open. An
// unfinished transaction is rolled back and reported unless the callback
// failed; unclosed rows are closed.
func TestRunPinnedReturnsWithWorkLeftOpen(t *testing.T) {
	ctx := context.Background()
	errFn := errors.New("callback failed")
	leaveTx := func(opts liteorm.TxOptions, ret error) func(*liteorm.DB) error {
		return func(p *liteorm.DB) error {
			tx, err := p.BeginTx(ctx, opts)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO pinned_rows (id) VALUES (10)"); err != nil {
				return err
			}
			return ret
		}
	}
	const reported = "liteorm: the RunPinned callback returned without ending a transaction it began, which was rolled back"
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS pinned_rows", "CREATE TABLE pinned_rows (id INT PRIMARY KEY)",
				"INSERT INTO pinned_rows (id) VALUES (1), (2), (3)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS pinned_rows") })
			for _, tc := range []struct {
				name string
				fn   func(*liteorm.DB) error
				want string // the error's text; "" for none
			}{
				{"open transaction", leaveTx(liteorm.TxOptions{}, nil), reported},
				{"open transaction at a level of its own", leaveTx(liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}, nil), reported},
				{"open transaction and a failed callback", leaveTx(liteorm.TxOptions{}, errFn), errFn.Error()},
				{"open rows", func(p *liteorm.DB) error {
					rows, err := p.QueryContext(ctx, "SELECT id FROM pinned_rows")
					if err == nil && !rows.Next() {
						return errors.New("no row")
					}
					return err
				}, ""},
				{"open rows in an open transaction", func(p *liteorm.DB) error {
					tx, err := p.Begin(ctx)
					if err != nil {
						return err
					}
					_, err = tx.QueryContext(ctx, "SELECT id FROM pinned_rows")
					return err
				}, reported},
				{"finished transaction", func(p *liteorm.DB) error {
					tx, err := p.Begin(ctx)
					if err != nil {
						return err
					}
					return tx.Rollback(ctx)
				}, ""},
				{"nested on the pinned handle", func(p *liteorm.DB) error { return p.RunPinned(ctx, leaveTx(liteorm.TxOptions{}, nil)) }, reported},
			} {
				t.Run(tc.name, func(t *testing.T) {
					err := runPinned(t, b.db, tc.fn)
					if got := errText(err); got != tc.want {
						t.Errorf("RunPinned = %q, want %q", got, tc.want)
					}
					// The pool's one connection is free, outside any
					// transaction, and the unfinished insert is gone.
					qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					var n int
					if err := scanOne(qctx, b.db, "SELECT COUNT(*) FROM pinned_rows", &n); err != nil || n != 3 {
						t.Errorf("after RunPinned: %d rows (err %v), want the 3 committed ones", n, err)
					}
				})
			}
		})
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestPinnedHandleAfterRunPinned: a pinned handle kept past its callback, and
// what was begun on it, return an error instead of using a connection that
// belongs to someone else.
func TestPinnedHandleAfterRunPinned(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			var kept *liteorm.DB
			var tx *liteorm.BoundTx
			if err := runPinned(t, b.db, func(p *liteorm.DB) (err error) {
				kept = p
				tx, err = p.Begin(ctx)
				return err
			}); err == nil {
				t.Error("RunPinned returned no error for an open transaction")
			}
			_, execErr := kept.ExecContext(ctx, "SELECT 1")
			_, queryErr := kept.QueryContext(ctx, "SELECT 1")
			_, beginErr := kept.Begin(ctx)
			_, serializableErr := kept.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
			errs := map[string]error{
				"ExecContext": execErr, "QueryContext": queryErr, "Begin": beginErr, "BeginTx": serializableErr,
			}
			if bi, ok := kept.Querier().(liteorm.BulkInserter); ok {
				_, errs["CopyFrom"] = bi.CopyFrom(ctx, "pinned_rows", []string{"id"}, nil)
			}
			for op, err := range errs {
				if !errors.Is(err, sql.ErrConnDone) {
					t.Errorf("%s on the released handle = %v, want sql.ErrConnDone", op, err)
				}
			}
			if _, err := tx.ExecContext(ctx, "SELECT 1"); !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("a statement in the transaction RunPinned ended = %v, want sql.ErrTxDone", err)
			}
		})
	}
}
