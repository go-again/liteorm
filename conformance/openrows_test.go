package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type orRow struct {
	ID   int64
	Note string `orm:"note,size:200"`
}

// TestStatementWithOpenRows: a connection of MySQL, MariaDB, SQL Server or Postgres sends the
// rows of one query at a time. In a transaction, or on a pinned connection, a statement in
// the middle of another query's rows is an error at once, and the transaction goes on.
func TestStatementWithOpenRows(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dropTables(t, b.db, "or_row")
			t.Cleanup(func() { dropTables(t, b.db, "or_row") })
			if err := orm.AutoMigrate[orRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			many := make([]orRow, 2000)
			for i := range many {
				many[i].Note = strings.Repeat("x", 200)
			}
			if err := query.NewRepo[orRow](b.db).InsertMany(ctx, many); err != nil {
				t.Fatal(err)
			}
			sqlite := b.id == conformance.BackendSQLite
			within := func(tx liteorm.Transactor) error {
				rows := orm.NewRepo[orRow](tx)
				inside := map[string]func() error{
					"Get":     func() error { _, err := rows.Limit(1).Find(ctx); return err },
					"Updates": func() error { return rows.Updates(ctx, &orRow{ID: 1, Note: "y"}) },
					"Transaction": func() error {
						return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error { return nil })
					},
				}
				for name, run := range inside {
					var got error
					for _, err := range query.Select[orRow](tx).Iter(ctx) {
						if err != nil {
							return err
						}
						got = run()
						break
					}
					if (got == nil) != sqlite {
						t.Errorf("%s among the rows of another query: %v", name, got)
					}
					if err := run(); err != nil {
						t.Errorf("%s after them: %v", name, err)
					}
				}
				for range query.Select[orRow](tx).Iter(ctx) { // read to the end
				}
				return rows.Updates(ctx, &orRow{ID: 1, Note: "end"})
			}
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return within(tx) }); err != nil {
				t.Errorf("transaction: %v", err)
			}
			if got, err := orm.NewRepo[orRow](b.db).Get(ctx, 1); err != nil || got.Note != "end" {
				t.Errorf("stored %q, %v", got.Note, err)
			}
			if err := b.db.RunPinned(ctx, func(db *liteorm.DB) error { return within(db) }); err != nil && !errors.Is(err, liteorm.ErrNoConnPinning) {
				t.Errorf("pinned connection: %v", err)
			}
		})
	}
}

// TestNestedRollbackWithOpenRows: a nested transaction that fails, or panics, among the rows
// of a query it runs is undone like any other, and the outer one goes on. When its context
// was cancelled the connection may be gone, and with it the outer transaction, whose
// statements and Commit are errors then. In no case is the nested work stored without the outer one's.
func TestNestedRollbackWithOpenRows(t *testing.T) {
	errStop := errors.New("stop")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dropTables(t, b.db, "or_row")
			t.Cleanup(func() { dropTables(t, b.db, "or_row") })
			if err := orm.AutoMigrate[orRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			many := make([]orRow, 2000)
			for i := range many {
				many[i].Note = strings.Repeat("x", 200)
			}
			if err := query.NewRepo[orRow](b.db).InsertMany(ctx, many); err != nil {
				t.Fatal(err)
			}
			// open leaves the rows of a query open, with the write before them.
			open := func(tx *liteorm.BoundTx, note string) (liteorm.Rows, error) {
				if err := orm.NewRepo[orRow](tx).Updates(ctx, &orRow{ID: 1, Note: note}); err != nil {
					return nil, err
				}
				rows, err := tx.QueryContext(ctx, "SELECT id, note FROM or_row")
				if err == nil && !rows.Next() {
					err = errors.New("no row")
				}
				return rows, err
			}
			ends := map[string]func(outer *liteorm.BoundTx) (liteorm.Rows, error){
				"error": func(outer *liteorm.BoundTx) (rows liteorm.Rows, _ error) {
					return rows, liteorm.Transaction(ctx, outer, func(tx *liteorm.BoundTx) (err error) {
						if rows, err = open(tx, "error"); err != nil {
							return err
						}
						return errStop
					})
				},
				"panic": func(outer *liteorm.BoundTx) (rows liteorm.Rows, err error) {
					defer func() { err, _ = recover().(error) }()
					return nil, liteorm.Transaction(ctx, outer, func(tx *liteorm.BoundTx) (err error) {
						if rows, err = open(tx, "panic"); err != nil {
							return err
						}
						panic(errStop)
					})
				},
				"rows of the outer one": func(outer *liteorm.BoundTx) (rows liteorm.Rows, _ error) {
					return rows, liteorm.Transaction(ctx, outer, func(tx *liteorm.BoundTx) (err error) {
						if err := orm.NewRepo[orRow](tx).Updates(ctx, &orRow{ID: 1, Note: "outer"}); err != nil {
							return err
						}
						if rows, err = open(outer, "outer"); err != nil {
							return err
						}
						return errStop
					})
				},
				"nil": func(outer *liteorm.BoundTx) (rows liteorm.Rows, _ error) {
					err := liteorm.Transaction(ctx, outer, func(tx *liteorm.BoundTx) (err error) {
						rows, err = open(tx, "nil")
						return err
					})
					if err == nil {
						return rows, errors.New("a savepoint was released among open rows")
					}
					return rows, errStop
				},
				"cancel": func(outer *liteorm.BoundTx) (rows liteorm.Rows, _ error) {
					nested, cancel := context.WithCancel(ctx)
					defer cancel()
					err := liteorm.Transaction(nested, outer, func(tx *liteorm.BoundTx) (err error) {
						if err = orm.NewRepo[orRow](tx).Updates(ctx, &orRow{ID: 1, Note: "cancel"}); err != nil {
							return err
						}
						if rows, err = tx.QueryContext(nested, "SELECT id, note FROM or_row"); err != nil {
							return err
						}
						rows.Next()
						cancel()
						return nil
					})
					if !errors.Is(err, context.Canceled) {
						return rows, fmt.Errorf("after a cancelled context: %w", err)
					}
					return rows, errStop
				},
				"Rollback": func(outer *liteorm.BoundTx) (liteorm.Rows, error) {
					tx, err := outer.Begin(ctx)
					if err != nil {
						return nil, err
					}
					rows, err := open(tx, "rollback")
					if err != nil {
						return rows, err
					}
					if err := tx.Rollback(ctx); err != nil {
						return rows, err
					}
					return rows, errStop
				},
			}
			if b.id == conformance.BackendSQLite {
				delete(ends, "nil") // SQLite releases a savepoint among open rows
			}
			kept := many[1].Note // what row 2 holds
			for name, end := range ends {
				err := liteorm.Transaction(ctx, b.db, func(outer *liteorm.BoundTx) error {
					repo := orm.NewRepo[orRow](outer)
					if err := repo.Updates(ctx, &orRow{ID: 2, Note: name}); err != nil {
						return err
					}
					rows, err := end(outer)
					if err == nil || err.Error() != errStop.Error() {
						t.Errorf("%s: the nested transaction returned %v", name, err)
					}
					if b.id != conformance.BackendSQLite && rows != nil {
						for rows.Next() {
						}
						if rows.Err() == nil {
							t.Errorf("%s: rows cut short end without an error", name)
						}
					}
					if rows != nil {
						_ = rows.Close()
					}
					got, err := repo.Get(ctx, 1)
					if err == nil && got.Note != many[0].Note {
						t.Errorf("%s: the row holds %.10q after the nested transaction", name, got.Note)
					}
					if name == "cancel" {
						return nil // a lost transaction must not commit without an error
					}
					return err
				})
				second := name
				switch {
				case err != nil && name == "cancel":
					t.Logf("%s: outer transaction: %v", name, err)
					second = kept
				case err != nil:
					t.Errorf("%s: outer transaction: %v", name, err)
				default:
					kept = name
				}
				for id, want := range map[int64]string{1: many[0].Note, 2: second} {
					if got, err := orm.NewRepo[orRow](b.db).Get(ctx, id); err != nil || got.Note != want {
						t.Errorf("%s: row %d stored %.10q, %v", name, id, got.Note, err)
					}
				}
			}
		})
	}
}
