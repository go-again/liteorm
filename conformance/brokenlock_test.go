package conformance_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/migrate"
	"liteorm.org/orm"
)

type clItem struct {
	ID   int64
	Name string `orm:"name,size:40,index"`
}

func (clItem) TableName() string { return "cl_items" }

// breakAt is an observer that breaks an operation off at the n-th statement of its context:
// the context ends once the statement has run, or the statement alone fails.
type breakAt struct {
	left   int
	alone  bool
	cancel context.CancelFunc
}

type breakAtKey struct{}

func (b *breakAt) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	if ctx.Value(breakAtKey{}) == nil {
		return ctx
	}
	if b.left--; b.left == 0 && b.alone {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	return ctx
}

func (b *breakAt) AfterQuery(ctx context.Context, _ *liteorm.QueryEvent) {
	if ctx.Value(breakAtKey{}) != nil && b.left == 0 && !b.alone {
		b.cancel()
		time.Sleep(2 * time.Millisecond) // for database/sql to roll back by itself
	}
}

// TestBrokenMigrationLeavesNoLock: a migration whose context ends after one of its statements,
// or that has one fail, whichever it is, leaves no lock on a connection of its pool, so
// another program can migrate.
func TestBrokenMigrationLeavesNoLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cl.db")
	inGo := func(noTx bool) func(context.Context, *liteorm.DB) error {
		return func(ctx context.Context, db *liteorm.DB) error {
			up := func(ctx context.Context, tx liteorm.Transactor) error { return orm.AutoMigrate[clItem](ctx, tx) }
			_, err := migrate.NewGoMigrator(db, migrate.WithHistoryTable("cl_history", "name")).Up(ctx, []migrate.GoMigration{{Name: "items", NoTx: noTx, Up: up}})
			return err
		}
	}
	ways := []struct {
		name string
		run  func(context.Context, *liteorm.DB) error
	}{
		{"AutoMigrate", func(ctx context.Context, db *liteorm.DB) error { return orm.AutoMigrate[clItem](ctx, db) }},
		{"AutoMigrate in a transaction", func(ctx context.Context, db *liteorm.DB) error {
			return liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error { return orm.AutoMigrate[clItem](ctx, tx) })
		}},
		{"migration in Go", inGo(false)},
		{"migration in Go without a transaction", inGo(true)},
	}
	others := liveBackendsWith(t, path)
	c := &breakAt{}
	for i, b := range liveBackendsWith(t, path, liteorm.WithObserver(c)) {
		for _, way := range ways {
			if way.name == "migration in Go" && !b.db.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
				continue // it runs as the one without a transaction
			}
			for _, alone := range []bool{false, true} {
				what := "context"
				if alone {
					what = "statement"
				}
				t.Run(string(b.id)+"/"+way.name+"/"+what, func(t *testing.T) {
					other := others[i].db
					clean := func() { dropTables(t, other, "cl_items", "cl_history") }
					t.Cleanup(clean)
					for n := 1; ; n++ {
						clean()
						ctx, cancel := context.WithCancel(context.WithValue(t.Context(), breakAtKey{}, true))
						c.left, c.alone, c.cancel = n, alone, cancel
						err := way.run(ctx, b.db)
						cancel()
						if c.left > 0 { // it has fewer statements
							if err != nil {
								t.Fatal(err)
							}
							return
						}
						clean()
						ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
						err = way.run(ctx, other)
						cancel()
						if err != nil {
							t.Fatalf("another program, after a break at statement %d: %v", n, err)
						}
					}
				})
			}
		}
	}
}
