package liteorm

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// stepConn begins transactions that keep the context they began with and fail as told.
type stepConn struct {
	noTxConn
	beginErr, commitErr, rollbackErr error
	ctx                              context.Context
	commits, rollbacks               int
}

func (c *stepConn) Begin(ctx context.Context) (BackendTx, error) { return c.BeginTx(ctx, TxOptions{}) }
func (c *stepConn) BeginTx(ctx context.Context, _ TxOptions) (BackendTx, error) {
	c.ctx = ctx
	if c.beginErr != nil {
		return nil, c.beginErr
	}
	return stepTx{c}, nil
}

type stepTx struct{ *stepConn }

func (t stepTx) Commit(context.Context) error   { t.commits++; return t.commitErr }
func (t stepTx) Rollback(context.Context) error { t.rollbacks++; return t.rollbackErr }

// steps returns the SQL of the events o has seen, with a "!" after one that has an error.
func steps(o *recObserver) (out []string) {
	for _, ev := range o.aftr {
		s := ev.Op.String() + ":" + ev.SQL
		if ev.Err != nil {
			s += "!"
		}
		out = append(out, s)
	}
	return out
}

// TestObserver_TransactionSteps: each step that begins or ends a transaction is one event,
// and a call on a transaction that is over is none.
func TestObserver_TransactionSteps(t *testing.T) {
	ctx, boom := context.Background(), errors.New("boom")
	begin := func(t *testing.T, s Transactor) *Tx {
		t.Helper()
		tx, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	for name, c := range map[string]struct {
		conn stepConn
		run  func(t *testing.T, db *DB)
		want []string
	}{
		"commit, then the deferred rollback": {
			run: func(t *testing.T, db *DB) {
				tx := begin(t, db)
				_ = tx.Commit(ctx)
				_ = tx.Rollback(ctx)
			},
			want: []string{"begin:BEGIN", "commit:COMMIT"},
		},
		"rollback twice": {
			run: func(t *testing.T, db *DB) {
				tx := begin(t, db)
				_ = tx.Rollback(ctx)
				_ = tx.Rollback(ctx)
			},
			want: []string{"begin:BEGIN", "rollback:ROLLBACK"},
		},
		"savepoints": {
			run: func(t *testing.T, db *DB) {
				tx := begin(t, db)
				_ = begin(t, tx).Commit(ctx)
				_ = begin(t, tx).Rollback(ctx)
				_ = tx.Commit(ctx)
			},
			want: []string{
				"begin:BEGIN", "begin:SAVEPOINT", "commit:RELEASE SAVEPOINT",
				"begin:SAVEPOINT", "rollback:ROLLBACK TO SAVEPOINT", "commit:COMMIT",
			},
		},
		"a failed begin": {
			conn: stepConn{beginErr: boom},
			run: func(t *testing.T, db *DB) {
				if tx, err := db.Begin(ctx); tx != nil || !errors.Is(err, boom) {
					t.Errorf("Begin = %v, %v", tx, err)
				}
			},
			want: []string{"begin:BEGIN!"},
		},
		"a failed commit": {
			conn: stepConn{commitErr: boom, rollbackErr: sql.ErrTxDone},
			run: func(t *testing.T, db *DB) {
				tx := begin(t, db)
				if err := tx.Commit(ctx); !errors.Is(err, boom) {
					t.Errorf("Commit = %v", err)
				}
				_ = tx.Rollback(ctx)
			},
			want: []string{"begin:BEGIN", "commit:COMMIT!"},
		},
		"a savepoint whose release failed is still open": {
			conn: stepConn{commitErr: boom},
			run: func(t *testing.T, db *DB) {
				sp := begin(t, begin(t, db))
				_ = sp.Commit(ctx)
				_ = sp.Rollback(ctx)
			},
			want: []string{"begin:BEGIN", "begin:SAVEPOINT", "commit:RELEASE SAVEPOINT!", "rollback:ROLLBACK TO SAVEPOINT"},
		},
		"a rollback after the context's end": {
			conn: stepConn{rollbackErr: sql.ErrTxDone},
			run: func(t *testing.T, db *DB) {
				if err := begin(t, db).Rollback(ctx); !errors.Is(err, sql.ErrTxDone) {
					t.Errorf("Rollback = %v, want the backend's error", err)
				}
			},
			want: []string{"begin:BEGIN", "rollback:ROLLBACK"},
		},
		"a rollback of a transaction the database ended": {
			conn: stepConn{rollbackErr: ErrTransactionLost},
			run:  func(t *testing.T, db *DB) { _ = begin(t, db).Rollback(ctx) },
			want: []string{"begin:BEGIN", "rollback:ROLLBACK!"},
		},
		"a callback that ends its transaction itself": {
			run: func(t *testing.T, db *DB) {
				_ = Transaction(ctx, db, func(tx *Tx) error { return tx.Commit(ctx) })
			},
			want: []string{"begin:BEGIN", "rollback:ROLLBACK"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen []string
			o := &recObserver{name: "o", seen: &seen}
			c.run(t, New(&c.conn, sqlgen.SQLite, WithObserver(o)))
			if got := steps(o); !slices.Equal(got, c.want) {
				t.Errorf("events = %q, want %q", got, c.want)
			}
			for _, ev := range o.aftr {
				if ev.Rows != -1 || len(ev.Args) != 0 {
					t.Errorf("%s: %d rows, arguments %v", ev.SQL, ev.Rows, ev.Args)
				}
			}
			if slices.Contains(seen, "o:CTX-LOST") {
				t.Error("AfterQuery didn't get the context BeforeQuery returned")
			}
		})
	}
}

// TestObserver_TransactionOutlivesItsBegin: an observer that ends its derived context in
// AfterQuery doesn't end the transaction, the caller's cancellation does, and the
// transaction's context has the observer's values.
func TestObserver_TransactionOutlivesItsBegin(t *testing.T) {
	for name, caller := range map[string]context.Context{
		"background": context.Background(),
		"cancelable": t.Context(),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := caller, context.CancelFunc(func() {})
			if ctx.Done() != nil {
				ctx, cancel = context.WithCancel(ctx)
			}
			defer cancel()
			c := &stepConn{}
			if _, err := New(c, sqlgen.SQLite, WithObserver(&scopedObserver{})).Begin(ctx); err != nil {
				t.Fatal(err)
			}
			if err := c.ctx.Err(); err != nil {
				t.Errorf("the transaction's context ended with its BEGIN: %v", err)
			}
			if c.ctx.Value(spanKey{}) != "span" {
				t.Error("the transaction's context lost the observer's value")
			}
			if cancel(); ctx.Err() != nil && !errors.Is(c.ctx.Err(), context.Canceled) {
				t.Error("the caller's cancellation doesn't reach the transaction")
			}
		})
	}
}

// panicObserver panics before or after a statement of the kind op.
type panicObserver struct {
	op    QueryOp
	after bool
}

func (o panicObserver) BeforeQuery(ctx context.Context, ev *QueryEvent) context.Context {
	if ev.Op == o.op && !o.after {
		panic("observer boom")
	}
	return ctx
}

func (o panicObserver) AfterQuery(_ context.Context, ev *QueryEvent) {
	if ev.Op == o.op && o.after {
		panic("observer boom")
	}
}

// TestObserver_PanicAtTransactionStep: an observer that panics leaves no transaction open.
func TestObserver_PanicAtTransactionStep(t *testing.T) {
	ctx, boom := context.Background(), errors.New("boom")
	for _, c := range []struct {
		name               string
		o                  panicObserver
		fail               error // of the callback
		commits, rollbacks int
	}{
		{"before BEGIN", panicObserver{OpBegin, false}, nil, 0, 0},
		{"after BEGIN", panicObserver{OpBegin, true}, nil, 0, 1},
		{"before COMMIT", panicObserver{OpCommit, false}, nil, 0, 1},
		{"after COMMIT", panicObserver{OpCommit, true}, nil, 1, 0},
		{"before ROLLBACK", panicObserver{OpRollback, false}, boom, 0, 1},
		{"after ROLLBACK", panicObserver{OpRollback, true}, boom, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := &stepConn{}
			func() {
				defer func() {
					if v := recover(); v != any("observer boom") {
						t.Errorf("recovered %v, want the observer's panic", v)
					}
				}()
				_ = Transaction(ctx, New(conn, sqlgen.SQLite, WithObserver(c.o)), func(*Tx) error { return c.fail })
			}()
			if conn.commits != c.commits || conn.rollbacks != c.rollbacks {
				t.Errorf("%d commits and %d rollbacks, want %d and %d", conn.commits, conn.rollbacks, c.commits, c.rollbacks)
			}
		})
	}
}
