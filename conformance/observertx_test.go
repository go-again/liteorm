package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// txSteps records the steps of transactions. It derives a context for each statement and
// cancels it afterward, and panics where it is told to.
type txSteps struct {
	seen  []string
	panic string // the SQL to panic at
	after bool   // after it, not before
}

type txStepsKey struct{}

func (o *txSteps) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if ev.SQL == o.panic && !o.after {
		o.panic = ""
		panic("observer boom")
	}
	ctx, cancel := context.WithCancel(ctx)
	return context.WithValue(ctx, txStepsKey{}, cancel)
}

func (o *txSteps) AfterQuery(ctx context.Context, ev *liteorm.QueryEvent) {
	ctx.Value(txStepsKey{}).(context.CancelFunc)()
	switch ev.Op {
	case liteorm.OpBegin, liteorm.OpCommit, liteorm.OpRollback:
		s := ev.SQL
		if ev.Err != nil {
			s += ": " + ev.Err.Error()
		}
		o.seen = append(o.seen, s)
	}
	if ev.SQL == o.panic {
		o.panic = ""
		panic("observer boom")
	}
}

// TestObservedTransactions: observers see each step of a transaction on every backend, an
// observer that cancels its context after the BEGIN doesn't end the transaction, and one
// that panics leaves none open.
func TestObservedTransactions(t *testing.T) {
	ctx, boom := context.Background(), errors.New("boom")
	obs := &txSteps{}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/observertx.db", liteorm.WithObserver(obs)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ot_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ot_rows") })
			if _, err := b.db.Exec(ctx, "CREATE TABLE ot_rows (id INT, name VARCHAR(20))"); err != nil {
				t.Fatal(err)
			}
			insert := func(s liteorm.Session, name string) error {
				_, err := s.Exec(ctx, "INSERT INTO ot_rows (id, name) VALUES (1, '"+name+"')")
				return err
			}
			count := func() (n int) {
				t.Helper()
				if err := b.db.QueryRow(ctx, "SELECT COUNT(*) FROM ot_rows").Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			expect := func(what string, want ...string) {
				t.Helper()
				if !slices.Equal(obs.seen, want) {
					t.Errorf("%s: steps %q, want %q", what, obs.seen, want)
				}
				obs.seen = nil
			}

			obs.seen = nil
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				time.Sleep(20 * time.Millisecond) // for a rollback the observer's cancel would set off
				if err := insert(tx, "kept"); err != nil {
					return err
				}
				if err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error { return insert(sp, "kept too") }); err != nil {
					return err
				}
				if err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error { return errors.Join(insert(sp, "undone"), boom) }); !errors.Is(err, boom) {
					return err
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			expect("commit", "BEGIN", "SAVEPOINT", "RELEASE SAVEPOINT", "SAVEPOINT", "ROLLBACK TO SAVEPOINT", "COMMIT")
			if n := count(); n != 2 {
				t.Errorf("%d rows, want 2", n)
			}

			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error { return boom }); !errors.Is(err, boom) {
				t.Fatal(err)
			}
			expect("rollback", "BEGIN", "ROLLBACK")

			short, cancel := context.WithCancel(ctx)
			err = liteorm.Transaction(short, b.db, func(tx *liteorm.Tx) error {
				if err := insert(tx, "lost"); err != nil {
					return err
				}
				cancel()
				time.Sleep(50 * time.Millisecond) // for the backend's own rollback
				return short.Err()
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("a canceled transaction: %v", err)
			}
			expect("canceled", "BEGIN", "ROLLBACK")

			for _, at := range []string{"BEGIN", "COMMIT", "SAVEPOINT", "RELEASE SAVEPOINT", "ROLLBACK TO SAVEPOINT"} {
				for _, after := range []bool{false, true} {
					obs.panic, obs.after = at, after
					var err error
					v := recovered(t, func() {
						err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
							return liteorm.Transaction(ctx, tx, func(*liteorm.Tx) error {
								if at == "ROLLBACK TO SAVEPOINT" {
									return boom
								}
								return nil
							})
						})
					})
					if v != any("observer boom") {
						t.Errorf("%s, after %t: panic %v, error %v", at, after, v, err)
					}
					usable(t, b.db, "ot_rows")
				}
			}
			if n := count(); n != 2 {
				t.Errorf("%d rows, want 2", n)
			}
		})
	}
}
