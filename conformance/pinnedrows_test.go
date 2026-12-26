package conformance_test

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type shrRow struct {
	ID   int64
	Name string `orm:"name,size:200"`
}

func (shrRow) TableName() string { return "shr_rows" }

// TestPinnedHandleBesideItsTransaction: a pinned handle and the transaction begun on it are
// one connection. A statement on one of them among the open rows of the other is an error
// where the connection can't run it, and never hangs or ends the transaction.
func TestPinnedHandleBesideItsTransaction(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "shr_rows")
			t.Cleanup(func() { dropTables(t, b.db, "shr_rows") })
			if err := orm.AutoMigrate[shrRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			var rows []*shrRow // more than a driver reads ahead
			for range 2000 {
				rows = append(rows, &shrRow{Name: strings.Repeat("x", 150)})
			}
			if err := orm.NewRepo[shrRow](b.db).CreateInBatches(ctx, rows, 0); err != nil {
				t.Fatal(err)
			}
			for name, among := range map[string]func(p *liteorm.DB, tx *liteorm.BoundTx) (reads, writes liteorm.Session){
				"rows of the transaction": func(p *liteorm.DB, tx *liteorm.BoundTx) (reads, writes liteorm.Session) { return tx, p },
				"rows of the handle":      func(p *liteorm.DB, tx *liteorm.BoundTx) (reads, writes liteorm.Session) { return p, tx },
			} {
				t.Run(name, func(t *testing.T) {
					want := orm.NewRepo[shrRow](b.db)
					before, err := want.Count(ctx)
					if err != nil {
						t.Fatal(err)
					}
					var written int64
					if v := recovered(t, func() {
						err = b.db.RunPinned(ctx, func(p *liteorm.DB) error {
							return liteorm.Transaction(ctx, p, func(tx *liteorm.BoundTx) error {
								reads, writes := among(p, tx)
								for _, err := range query.Select[shrRow](reads).Iter(ctx) {
									if err != nil {
										return err
									}
									if orm.NewRepo[shrRow](writes).Create(ctx, &shrRow{Name: "among"}) == nil {
										written++
									}
									break
								}
								written++
								return orm.NewRepo[shrRow](tx).Create(ctx, &shrRow{Name: "after"})
							})
						})
					}); v != nil || err != nil {
						t.Fatalf("panic %v, error %v", v, err)
					}
					if after, err := want.Count(ctx); err != nil || after != before+written {
						t.Errorf("%d rows, %v; want %d", after, err, before+written)
					}
					usable(t, b.db, "shr_rows")
				})
			}
			for name, end := range map[string]error{"commit": nil, "rollback": errors.New("undo")} {
				t.Run("the handle after a "+name+" with open rows", func(t *testing.T) {
					if b.id == conformance.BackendPostgres {
						t.Skip("pgx gives up the connection of a transaction that ends among its rows")
					}
					var err error
					if v := recovered(t, func() {
						err = b.db.RunPinned(ctx, func(p *liteorm.DB) error {
							_ = liteorm.Transaction(ctx, p, func(tx *liteorm.BoundTx) error {
								rows, err := tx.QueryContext(ctx, "SELECT id FROM shr_rows")
								if err == nil {
									rows.Next()
								}
								return cmp.Or(err, end)
							})
							return orm.NewRepo[shrRow](p).Create(ctx, &shrRow{Name: "next"})
						})
					}); v != nil || err != nil {
						t.Errorf("panic %v, error %v", v, err)
					}
					usable(t, b.db, "shr_rows")
				})
			}
			t.Run("a deferred rollback of a finished transaction", func(t *testing.T) {
				for name, end := range map[string]func(tx *liteorm.BoundTx) error{
					"commit":   func(tx *liteorm.BoundTx) error { return tx.Commit(ctx) },
					"rollback": func(tx *liteorm.BoundTx) error { return tx.Rollback(ctx) },
				} {
					err := b.db.RunPinned(ctx, func(p *liteorm.DB) error {
						tx, err := p.Begin(ctx)
						if err != nil {
							return err
						}
						if err := end(tx); err != nil {
							return err
						}
						rows, err := p.QueryContext(ctx, "SELECT id FROM shr_rows")
						if err != nil {
							return err
						}
						defer func() { _ = rows.Close() }()
						rows.Next()
						_ = tx.Rollback(ctx) // what a defer in the code of the transaction does
						n := 1
						for rows.Next() {
							n++
						}
						if err := rows.Err(); err != nil || n < 2000 {
							t.Errorf("after the %s: read %d rows, %v", name, n, err)
						}
						return nil
					})
					if err != nil {
						t.Error(name, err)
					}
				}
			})
			t.Run("rows of the handle at the commit", func(t *testing.T) {
				var err error
				if v := recovered(t, func() {
					err = b.db.RunPinned(ctx, func(p *liteorm.DB) error {
						return liteorm.Transaction(ctx, p, func(tx *liteorm.BoundTx) error {
							if err := orm.NewRepo[shrRow](tx).Create(ctx, &shrRow{Name: "kept"}); err != nil {
								return err
							}
							rows, err := p.QueryContext(ctx, "SELECT id FROM shr_rows")
							if err == nil {
								rows.Next()
							}
							return err
						})
					})
				}); v != nil || err != nil {
					t.Fatalf("panic %v, error %v", v, err)
				}
				if n, err := orm.NewRepo[shrRow](b.db).Where("name = ?", "kept").Count(ctx); err != nil || n != 1 {
					t.Errorf("%d rows, %v; want the one of the transaction", n, err)
				}
				usable(t, b.db, "shr_rows")
			})
		})
	}
}
