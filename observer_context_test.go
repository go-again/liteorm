package liteorm

import (
	"context"
	"errors"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// ctxRows are rows bound to the context their query ran under: reading fails
// once it ends, as it does for a database/sql or pgx result.
type ctxRows struct {
	ctx    context.Context
	left   int
	closed bool
}

func (r *ctxRows) Next() bool {
	if r.ctx.Err() != nil || r.closed || r.left == 0 {
		return false
	}
	r.left--
	return true
}
func (r *ctxRows) Scan(...any) error          { return r.ctx.Err() }
func (r *ctxRows) Columns() ([]string, error) { return []string{"n"}, nil }
func (r *ctxRows) Close() error               { r.closed = true; return nil }
func (r *ctxRows) Err() error                 { return r.ctx.Err() }
func (r *ctxRows) Values() ([]any, error)     { return []any{1}, r.ctx.Err() }

// ctxConn answers every query with rows bound to the query's context.
type ctxConn struct {
	noTxConn
	during func(ctx context.Context) error // runs inside QueryContext, when set
	ctx    context.Context                 // the last query's context
}

func (c *ctxConn) QueryContext(ctx context.Context, _ string, _ ...any) (Rows, error) {
	c.ctx = ctx
	if c.during != nil {
		if err := c.during(ctx); err != nil {
			return nil, err
		}
	}
	return &ctxRows{ctx: ctx, left: 3}, nil
}

type spanKey struct{}

// scopedObserver derives a cancellable context per statement and cancels it in
// AfterQuery, as one that scopes a span or a timer to the statement does.
type scopedObserver struct {
	cancel  context.CancelFunc
	lateCtx error // the derived context's error on entry to AfterQuery
}

func (o *scopedObserver) BeforeQuery(ctx context.Context, _ *QueryEvent) context.Context {
	ctx, o.cancel = context.WithCancel(context.WithValue(ctx, spanKey{}, "span"))
	return ctx
}

func (o *scopedObserver) AfterQuery(ctx context.Context, _ *QueryEvent) {
	o.lateCtx = ctx.Err()
	o.cancel()
}

// TestObserver_CancelInAfterQueryKeepsRows: an observer that ends its derived
// context in AfterQuery does not cut the caller's rows short.
func TestObserver_CancelInAfterQueryKeepsRows(t *testing.T) {
	c, o := &ctxConn{}, &scopedObserver{}
	db := New(c, sqlgen.SQLite, WithObserver(o))
	rows, err := db.QueryContext(context.Background(), "SELECT n")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil || n != 3 {
		t.Fatalf("read %d rows, err %v; want all 3", n, err)
	}
	if o.lateCtx != nil {
		t.Errorf("the derived context had ended before AfterQuery: %v", o.lateCtx)
	}
	if c.ctx.Value(spanKey{}) != "span" {
		t.Error("the query's context lost the observer's value")
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("Err after Close = %v, want nil", err)
	}
	if c.ctx.Err() == nil {
		t.Error("the query's context is still held after the rows were closed")
	}
}

// TestObserver_CallerCancelStopsRows: the caller's cancellation still reaches
// the rows of an observed query.
func TestObserver_CallerCancelStopsRows(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := New(&ctxConn{}, sqlgen.SQLite, WithObserver(&scopedObserver{})).QueryContext(ctx, "SELECT n")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatal("no first row")
	}
	cancel()
	if rows.Next() || !errors.Is(rows.Err(), context.Canceled) {
		t.Fatalf("after the caller cancelled: err = %v, want context.Canceled", rows.Err())
	}
}

// deadlineObserver gives each statement a deadline that has already passed.
type deadlineObserver struct{}

func (deadlineObserver) BeforeQuery(ctx context.Context, _ *QueryEvent) context.Context {
	ctx, cancel := context.WithTimeout(ctx, 0)
	context.AfterFunc(ctx, cancel)
	return ctx
}
func (deadlineObserver) AfterQuery(context.Context, *QueryEvent) {}

// TestObserver_DerivedDeadlineStopsStatement: a deadline an observer derives
// applies while the statement executes, and is reported as a deadline.
func TestObserver_DerivedDeadlineStopsStatement(t *testing.T) {
	c := &ctxConn{during: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	_, err := New(c, sqlgen.SQLite, WithObserver(deadlineObserver{})).QueryContext(context.Background(), "SELECT n")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}
