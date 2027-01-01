package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
)

// endObserver ends the context of a call when a savepoint is about to be released.
type endObserver struct{ cancel context.CancelFunc }

func (o *endObserver) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if ev.Op == liteorm.OpCommit && o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	return ctx
}

func (*endObserver) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// TestNestedTransactionNotReleased: when the savepoint of a nested Transaction can't be
// released, nothing that it did is stored with the transaction around it, which goes on.
func TestNestedTransactionNotReleased(t *testing.T) {
	ctx := context.Background()
	o := &endObserver{}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/nested.db", liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lost_rows")
			t.Cleanup(func() { dropTables(t, b.db, "lost_rows") })
			if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				if err := lostAdd(ctx, tx, "before"); err != nil {
					return err
				}

				// Its context ends as it commits.
				short, cancel := context.WithCancel(ctx)
				defer cancel()
				err := liteorm.Transaction(short, tx, func(sp *liteorm.Tx) error {
					o.cancel = cancel
					return lostAdd(short, sp, "canceled")
				})
				o.cancel = nil
				if b.id == conformance.BackendMSSQL { // where nothing is sent that could fail
					if err != nil {
						t.Errorf("the nested transaction: %v", err)
					}
				} else if !errors.Is(err, context.Canceled) || errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("the nested transaction: %v, want the error of its context", err)
				}

				// Its function says nothing of a statement that failed.
				err = liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
					if err := lostAdd(ctx, sp, "ignored"); err != nil {
						return err
					}
					if err := lostAdd(ctx, sp, "before"); !errors.Is(err, liteorm.ErrUnique) {
						t.Errorf("the second row of a name: %v", err)
					}
					return nil
				})
				if b.id == conformance.BackendPostgres && !errors.Is(err, liteorm.ErrUnique) || b.id != conformance.BackendPostgres && err != nil {
					t.Errorf("the nested transaction with a statement that failed: %v", err)
				}
				return lostAdd(ctx, tx, "after")
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"after", "before", "ignored"}
			switch b.id {
			case conformance.BackendPostgres: // takes nothing of a transaction with an error in it
				want = []string{"after", "before"}
			case conformance.BackendMSSQL:
				want = []string{"after", "before", "canceled", "ignored"}
			}
			if got := lostNames(t, b.db); !slices.Equal(got, want) {
				t.Errorf("stored %v, want %v", got, want)
			}
		})
	}
}
