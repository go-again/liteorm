package random_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// cancelHelpers are what the printed program needs for a context that ends at a statement.
// The tests use a copy of them.
const cancelHelpers = `type canceller struct {
	left   int
	after  bool
	wait   time.Duration // cancel so long after the statement began
	cancel context.CancelFunc
	up     *canceller
}

type cancelKey struct{}

// cancelAt gives a context that is cancelled before its n-th statement or after it, or, with
// a wait, while it runs.
func cancelAt(ctx context.Context, n int, after bool, wait time.Duration) context.Context {
	c := &canceller{left: n, after: after, wait: wait}
	c.up, _ = ctx.Value(cancelKey{}).(*canceller)
	ctx, c.cancel = context.WithCancel(ctx)
	return context.WithValue(ctx, cancelKey{}, c)
}

// begunWith begins its transactions with a context of its own.
type begunWith struct {
	*liteorm.DB
	ctx context.Context
}

func (b begunWith) Begin(context.Context) (*liteorm.BoundTx, error) { return b.DB.Begin(b.ctx) }

type cancelObserver struct{}

func (cancelObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	c, _ := ctx.Value(cancelKey{}).(*canceller)
	for ; c != nil; c = c.up {
		if c.left--; c.left == 0 && !c.after {
			if c.wait > 0 {
				time.AfterFunc(c.wait, c.cancel)
			} else {
				c.cancel()
			}
		}
	}
	return ctx
}

func (cancelObserver) AfterQuery(ctx context.Context, _ *liteorm.QueryEvent) {
	c, _ := ctx.Value(cancelKey{}).(*canceller)
	for ; c != nil; c = c.up {
		if c.left == 0 && c.after {
			c.cancel()
		}
	}
}

`

type canceller struct {
	left   int
	after  bool
	wait   time.Duration // cancel so long after the statement began
	cancel context.CancelFunc
	up     *canceller
}

type cancelKey struct{}

func cancelAt(ctx context.Context, n int, after bool, wait time.Duration) context.Context {
	c := &canceller{left: n, after: after, wait: wait}
	c.up, _ = ctx.Value(cancelKey{}).(*canceller)
	ctx, c.cancel = context.WithCancel(ctx)
	return context.WithValue(ctx, cancelKey{}, c)
}

// begunWith begins its transactions with a context of its own.
type begunWith struct {
	*liteorm.DB
	ctx context.Context
}

func (b begunWith) Begin(context.Context) (*liteorm.BoundTx, error) { return b.DB.Begin(b.ctx) }

type cancelObserver struct{}

func (cancelObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	c, _ := ctx.Value(cancelKey{}).(*canceller)
	for ; c != nil; c = c.up {
		if c.left--; c.left == 0 && !c.after {
			if c.wait > 0 {
				time.AfterFunc(c.wait, c.cancel)
			} else {
				c.cancel()
			}
		}
	}
	return ctx
}

func (cancelObserver) AfterQuery(ctx context.Context, _ *liteorm.QueryEvent) {
	c, _ := ctx.Value(cancelKey{}).(*canceller)
	for ; c != nil; c = c.up {
		if c.left == 0 && c.after {
			c.cancel()
		}
	}
}

// uncounted is ctx for the statements of the test itself.
func uncounted(ctx context.Context) context.Context {
	return context.WithValue(ctx, cancelKey{}, (*canceller)(nil))
}

func isCancelled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, liteorm.ErrTransactionLost)
}

// ended reports whether ctx has, or the context of the transaction it is used in.
func (r *runner) ended(ctx context.Context) bool {
	return ctx.Err() != nil || r.begun != nil && r.begun.Err() != nil
}

func (o *op) cancelCode() string {
	return fmt.Sprintf("cancelAt(ctx, %d, %t, %d)", o.cancel, o.cancelAfter, o.cancelWait)
}

// cancelStep runs an operation whose own context ends during it.
func (r *runner) cancelStep(ctx context.Context, sess liteorm.Session, o *op, next *state, want expectation, indent string) (errClass, error) {
	own := cancelAt(ctx, o.cancel, o.cancelAfter, o.cancelWait)
	got := models[o.schema.table].run(own, sess, o)
	r.done++
	r.wroteTwice(&got)
	r.code = append(r.code, indent+strings.Replace(got.code, "(ctx", "("+o.cancelCode(), 1))
	wrong := want.check(&got)
	if wrong == nil && got.class == noError {
		r.st = next
		if !r.ended(ctx) && own.Err() == nil {
			return got.class, r.compare(ctx, sess)
		}
	}
	inTx := sess != liteorm.Session(r.db)
	if inTx && r.ended(ctx) && (errors.Is(got.err, sql.ErrTxDone) || isCancelled(got.err)) {
		// The transaction's context ended, and that of the call may not know it yet.
		r.cancels++
		return errCancelled, nil
	}
	switch {
	case own.Err() == nil && wrong != nil:
		return got.class, wrong
	case own.Err() == nil && inTx && got.class != errNoRows && got.class != errRefused && got.class != errUnfiltered:
		return got.class, nil // the transaction is over, on Postgres at least
	case own.Err() == nil, wrong == nil && !inTx:
		return got.class, r.compare(ctx, sess)
	case wrong != nil && !isCancelled(got.err):
		return got.class, fmt.Errorf("the context was cancelled: %w", wrong)
	}
	r.cancels++
	if inTx {
		return errCancelled, nil // the documentation says to end the transaction
	}
	// The statement ran or it didn't. A server that lost its client may still run it.
	if o.cancelWait > 0 && r.target.traits.name != "sqlite" {
		if err := r.settle(ctx); err != nil {
			return errCancelled, err
		}
	}
	if r.compare(ctx, sess) == nil {
		return errCancelled, nil
	}
	before := r.st
	r.st = next
	err := r.compare(ctx, sess)
	if err != nil {
		r.st = before
		return errCancelled, fmt.Errorf("a cancelled call left neither the rows from before nor all of its own: %w", err)
	}
	return errCancelled, nil
}

// settle waits for the statements of clients that are gone. Postgres tells when the last one
// has ended, which takes long on a busy server; for the others a moment has to do.
func (r *runner) settle(ctx context.Context) error {
	time.Sleep(100 * time.Millisecond)
	if r.target.traits.name != "postgres" {
		return nil
	}
	for range 500 {
		var n int
		err := r.db.QueryRowContext(uncounted(ctx), "SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend' AND pid <> pg_backend_pid() AND state <> 'idle'").Scan(&n)
		if err != nil || n == 0 {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("a statement of a client that is gone still runs")
}

// annotate lets the contexts of some operations end.
func annotate(g *generator, ops []*op, during bool) {
	for _, o := range ops {
		percent := 15
		if o.verb == transaction {
			percent = 50
			annotate(g, o.body, during)
		}
		if g.chance(percent) {
			o.cancel, o.cancelAfter = 1+g.IntN(3), g.chance(50)
			if o.verb == transaction {
				o.cancel, o.cancelBegin = 1+g.IntN(6), g.chance(40)
			}
			if during {
				o.cancelAfter, o.cancelWait = false, time.Duration(1+g.IntN(400))*time.Microsecond
			}
		}
	}
}

// moreTransactions replaces operations by transactions with others in them.
func moreTransactions(g *generator, ops []*op) {
	for i := 2 * len(modelList); i < len(ops); i++ {
		if g.chance(40) {
			o := &op{verb: transaction, limit: -1, offset: -1, fail: g.chance(25)}
			for range 1 + g.IntN(4) {
				o.body = append(o.body, g.op(2))
			}
			ops[i] = o
		}
	}
}

// idle waits until no connection is in use.
func (r *runner) idle() error {
	for range 200 {
		stats, ok := r.db.Stats()
		if !ok || stats.InUse == 0 {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("a connection is still in use")
}

// TestRandomCancel runs the sequences of TestRandom with contexts that end before or after
// one of the statements they are for: of a single call, of a transaction, of its Begin alone,
// and of a transaction nested in another that goes on. A call has to leave all of its rows or none, a transaction that
// didn't commit none, and what follows a nested one has to be stored with the rest or refused.
// With LITEORM_RANDOM_DURING they end while the statement runs, at a moment that is never the
// same twice.
func TestRandomCancel(t *testing.T) {
	first, count, size := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 25), envInt("LITEORM_RANDOM_OPS", 40)
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := &runner{target: tg, idles: true}
			db, err := tg.open(ctx, func() time.Time { return r.st.now }, liteorm.WithObserver(cancelObserver{}))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r.db = db
			r.target.traits.features = db.Dialect().Features()
			r.hunt(ctx, t, first, count, size, func(seed uint64) []*op {
				ops := slices.Clone(sequence(seed, size))
				g := newGenerator(seed ^ 0xca9ce1)
				moreTransactions(g, ops)
				annotate(g, ops[2*len(modelList):], os.Getenv("LITEORM_RANDOM_DURING") != "")
				return ops
			})
			t.Logf("%d cancelled calls and transactions, %d transactions lost", r.cancels, r.losses)
		})
	}
}
