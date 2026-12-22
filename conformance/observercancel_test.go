package conformance_test

import (
	"context"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// cancelingObserver scopes a cancellable context to each statement.
type cancelingObserver struct{}

type cancelKey struct{}

func (cancelingObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	return context.WithValue(ctx, cancelKey{}, cancel)
}

func (cancelingObserver) AfterQuery(ctx context.Context, _ *liteorm.QueryEvent) {
	ctx.Value(cancelKey{}).(context.CancelFunc)()
}

type wideRow struct {
	ID  int64
	Pad string
}

func (wideRow) TableName() string { return "wide_rows" }

// TestObserverCancelKeepsRowsAllBackends: a result too large to be buffered is
// read whole although the observer cancelled its own context when the query
// returned, and the connection is free afterwards.
func TestObserverCancelKeepsRowsAllBackends(t *testing.T) {
	ctx := context.Background()
	const rows = 20000
	for _, b := range singleConnBackends(t, liteorm.WithObserver(cancelingObserver{})) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			execAll(t, b.db, "DROP TABLE IF EXISTS wide_rows")
			if err := orm.AutoMigrate[wideRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS wide_rows") })
			batch := make([]wideRow, rows)
			for i := range batch {
				batch[i] = wideRow{Pad: strings.Repeat("0123456789", 20)}
			}
			if err := query.NewRepo[wideRow](b.db).InsertMany(ctx, batch); err != nil {
				t.Fatal(err)
			}
			got, err := query.Select[wideRow](b.db).All(ctx)
			if err != nil || len(got) != rows {
				t.Fatalf("read %d rows, %v; want %d", len(got), err, rows)
			}
			if n, err := query.Select[wideRow](b.db).Count(ctx); err != nil || n != rows {
				t.Errorf("count = %d, %v", n, err)
			}
		})
	}
}
