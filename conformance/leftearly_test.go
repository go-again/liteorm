package conformance_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type leRow struct {
	ID   int64 `orm:"id,pk,noauto"`
	N    int64
	Kids []leKid `orm:"fk:row_id"`
}

func (leRow) TableName() string { return "le_rows" }

type leKid struct {
	ID    int64
	RowID int64 `orm:"row_id"`
}

func (leKid) TableName() string { return "le_kids" }

// leHook ends the call from a hook of leRow.
type leHook struct{}

func (r *leRow) AfterUpdate(ctx context.Context, ev *orm.Event[leRow]) error {
	if end, ok := ctx.Value(leHook{}).(func() error); ok {
		// Rows that are open in a transaction as the call ends.
		if _, err := ev.Sess.Query(ctx, "SELECT id FROM le_kids"); err != nil {
			return err
		}
		return end()
	}
	return nil
}

// TestLeftEarly: a loop over rows that is left, and a callback that fails, panics or ends
// its goroutine, in the middle of a result and of a nested transaction, give the connection
// back at once, leave no goroutine, and no work of theirs is stored.
func TestLeftEarly(t *testing.T) {
	errEnd := errors.New("enough")
	ends := map[string]func() error{
		"error": func() error { return errEnd },
		"panic": func() error { panic(errEnd) },
		"exit":  func() error { runtime.Goexit(); return nil },
	}
	ctx := context.Background()
	add := func(s liteorm.Session, by int64) error {
		_, err := query.Update[leRow](s).Set(query.Col[int64]("n").Inc(by)).Where("id = 1").Exec(ctx)
		return err
	}
	// inTx writes, goes on in a savepoint that reads, and ends there.
	inTx := func(end func() error, opts ...liteorm.TxOptions) func(tx *liteorm.Tx) error {
		return func(tx *liteorm.Tx) error {
			if err := add(tx, 1); err != nil {
				return err
			}
			return liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
				if err := add(sp, 1); err != nil {
					return err
				}
				for _, err := range query.Select[leRow](sp).Iter(ctx) {
					if err != nil {
						return err
					}
					return end()
				}
				return nil
			})
		}
	}
	calls := map[string]func(db *liteorm.DB, end func() error) error{
		"Iter": func(db *liteorm.DB, end func() error) error {
			for _, err := range query.Select[leRow](db).Iter(ctx) {
				if err != nil {
					return err
				}
				return end()
			}
			return nil
		},
		"Iter in Iter": func(db *liteorm.DB, end func() error) error {
			for _, err := range query.Select[leRow](db).Iter(ctx) {
				if err != nil {
					return err
				}
				for _, err := range query.Select[leRow](db).Iter(ctx) {
					if err != nil {
						return err
					}
					return end()
				}
			}
			return nil
		},
		"FindInBatches": func(db *liteorm.DB, end func() error) error {
			return orm.NewRepo[leRow](db).FindInBatches(ctx, 2, func([]leRow) error { return end() })
		},
		"Transaction": func(db *liteorm.DB, end func() error) error {
			return liteorm.Transaction(ctx, db, inTx(end))
		},
		"Transaction at a level of its own": func(db *liteorm.DB, end func() error) error {
			return liteorm.Transaction(ctx, db, inTx(end), liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
		},
		"Transaction with a context that can end": func(db *liteorm.DB, end func() error) error {
			short, cancel := context.WithCancel(ctx)
			defer cancel()
			return liteorm.Transaction(short, db, inTx(end))
		},
		"TransactionRetry": func(db *liteorm.DB, end func() error) error {
			return liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 3}, inTx(end))
		},
		"RunPinned": func(db *liteorm.DB, end func() error) error {
			return db.RunPinned(ctx, func(pinned *liteorm.DB) error {
				return liteorm.Transaction(ctx, pinned, inTx(end))
			})
		},
		"RunPinned with open rows": func(db *liteorm.DB, end func() error) error {
			return db.RunPinned(ctx, func(pinned *liteorm.DB) error {
				if _, err := pinned.Query(ctx, "SELECT id FROM le_rows"); err != nil {
					return err
				}
				return end()
			})
		},
		"hook in a transaction": func(db *liteorm.DB, end func() error) error {
			return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
				return orm.NewRepo[leRow](tx).Update(context.WithValue(ctx, leHook{}, end), &leRow{ID: 1, N: 50})
			})
		},
	}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/early.db", liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 2, MaxIdle: 2})) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "le_kids", "le_rows")
			t.Cleanup(func() { dropTables(t, b.db, "le_kids", "le_rows") })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{leRow{}, leKid{}}); err != nil {
				t.Fatal(err)
			}
			rows := make([]leRow, 500)
			for i := range rows {
				rows[i].ID = int64(i + 1)
			}
			if err := query.NewRepo[leRow](b.db).InsertMany(ctx, rows); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[leKid](b.db).InsertMany(ctx, []leKid{{RowID: 1}, {RowID: 1}}); err != nil {
				t.Fatal(err)
			}
			before := -1
			for name, run := range calls {
				for how, end := range ends {
					var err error
					v := recovered(t, func() { err = run(b.db, end) })
					if how == "error" && !errors.Is(err, errEnd) || how == "panic" && v != any(errEnd) || how == "exit" && (v != nil || err != nil) {
						t.Errorf("%s, %s: panic %v, error %v", name, how, v, err)
					}
					usable(t, b.db, "le_rows")
					row, err := query.NewRepo[leRow](b.db).Get(ctx, 1)
					if err != nil || row.N != 0 {
						t.Fatalf("%s, %s: the row holds %d, %v; want 0", name, how, row.N, err)
					}
				}
				if before < 0 {
					before = runtime.NumGoroutine()
				}
			}
			// A connection's own goroutines may come and go with it.
			for end := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before+4; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					buf := make([]byte, 1<<18)
					t.Fatalf("%d goroutines, and %d after the first call\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
				}
			}
		})
	}
}
