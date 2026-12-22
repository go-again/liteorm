package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// countObserver counts the statements that completed.
type countObserver struct{ n int }

func (o *countObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}
func (o *countObserver) AfterQuery(context.Context, *liteorm.QueryEvent) { o.n++ }

// TestQueryRowContextAllBackends: a one-row read scans its value, reports no row
// and a failed query from Scan, runs one observed statement, and gives its
// connection back each time (the pool has only one).
func TestQueryRowContextAllBackends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			setupQPItems(t, b)
			check := func(t *testing.T, queryRow func(ctx context.Context, q string, args ...any) *liteorm.Row) {
				before := o.n
				var n int64
				if err := queryRow(ctx, "SELECT COUNT(*) FROM qp_items").Scan(&n); err != nil || n != 5 {
					t.Errorf("COUNT(*) = %d, %v; want 5", n, err)
				}
				var name string
				if err := queryRow(ctx, "SELECT id, name FROM qp_items ORDER BY id").Scan(&n, &name); err != nil || n != 1 || name != "a" {
					t.Errorf("first of many = %d %q, %v; want 1 a", n, name, err)
				}
				if err := queryRow(ctx, "SELECT id FROM qp_items WHERE id = 99").Scan(&n); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("no row: %v, want ErrNoRows", err)
				}
				if o.n != before+3 {
					t.Errorf("%d statements observed, want 3", o.n-before)
				}
			}
			check(t, b.db.QueryRowContext)
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				check(t, tx.QueryRowContext)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var n int64
			if err := b.db.QueryRowContext(ctx, "SELEC 1").Scan(&n); err == nil || errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("syntax error: %v, want the database's error", err)
			}
		})
	}
}
