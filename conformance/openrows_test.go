package conformance_test

import (
	"context"
	"errors"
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
