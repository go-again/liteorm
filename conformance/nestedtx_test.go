package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type ntRow struct {
	ID   int64
	Name string `orm:"name,size:40,uniqueindex:ux_nt_name"`
}

func (ntRow) TableName() string { return "nt_rows" }

// TestTransactionInTransaction: a helper that runs its work in a transaction does so
// in a savepoint when it is called in another one: its failure, by an error of the
// database or by a context that ended, undoes its own rows alone.
func TestTransactionInTransaction(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "nt_rows")
			t.Cleanup(func() { dropTables(t, b.db, "nt_rows") })
			if err := orm.AutoMigrate[ntRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			// add stores its names in one transaction, whatever it is called on.
			add := func(ctx context.Context, on liteorm.Transactor, names ...string) (int64, error) {
				return liteorm.TransactionValue(ctx, on, func(tx *liteorm.BoundTx) (int64, error) {
					var last int64
					for _, n := range names {
						r := ntRow{Name: n}
						if err := orm.NewRepo[ntRow](tx).Create(ctx, &r); err != nil {
							return 0, err
						}
						last = r.ID
					}
					return last, nil
				})
			}
			stored := func() []string {
				t.Helper()
				names, err := query.Pluck(ctx, query.Select[ntRow](b.db).OrderBy(query.Asc(query.Col[string]("name"))), query.Col[string]("name"))
				if err != nil {
					t.Fatal(err)
				}
				return names
			}

			if _, err := add(ctx, b.db, "a", "b"); err != nil {
				t.Fatal(err)
			}
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if id, err := add(ctx, tx, "c"); err != nil || id == 0 {
					t.Errorf("nested: id %d, %v", id, err)
				}
				if _, err := add(ctx, tx, "d", "a"); !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("a duplicate in the nested one: %v", err)
				}
				inner, cancel := context.WithCancel(ctx)
				if err := liteorm.Transaction(inner, tx, func(sp *liteorm.BoundTx) error {
					_, err := add(inner, sp, "e")
					cancel()
					return err
				}); !errors.Is(err, context.Canceled) {
					t.Errorf("a context that ended in the nested one: %v", err)
				}
				err := liteorm.Transaction(ctx, tx, func(*liteorm.BoundTx) error { return nil }, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})
				if !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("an option on the nested one: %v", err)
				}
				_, err = add(ctx, tx, "f")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := stored(); !slices.Equal(got, []string{"a", "b", "c", "f"}) {
				t.Errorf("stored %v", got)
			}

			// What a nested one stored goes with the enclosing transaction.
			boom := errors.New("boom")
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if _, err := add(ctx, tx, "g"); err != nil {
					return err
				}
				return boom
			}); !errors.Is(err, boom) {
				t.Errorf("rolled back: %v", err)
			}
			if got := stored(); len(got) != 4 {
				t.Errorf("after a rollback, stored %v", got)
			}

			// What takes a Transactor runs statements on it, and hands it on as a Session.
			countAfter := func(on liteorm.Transactor, name string) (int64, error) {
				if _, err := add(ctx, on, name); err != nil {
					return 0, err
				}
				return query.Select[ntRow](on).Count(ctx)
			}
			if n, err := countAfter(b.db, "i"); err != nil || n != 5 {
				t.Errorf("on the database: %d, %v", n, err)
			}
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if n, err := countAfter(tx, "j"); err != nil || n != 6 {
					t.Errorf("on a transaction: %d, %v", n, err)
				}
				return boom
			}); !errors.Is(err, boom) {
				t.Error(err)
			}
			if got := stored(); len(got) != 5 {
				t.Errorf("after a rollback, stored %v", got)
			}

			// SQL Server has no read-only transactions.
			err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				_, err := add(ctx, tx, "h")
				return err
			}, liteorm.TxOptions{ReadOnly: true})
			want := liteorm.ErrReadOnly
			if b.id == conformance.BackendMSSQL {
				want = liteorm.ErrUnsupported
			}
			if !errors.Is(err, want) {
				t.Errorf("a write in a read-only transaction: %v, want %v", err, want)
			}
		})
	}
}
