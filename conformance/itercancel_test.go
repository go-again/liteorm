package conformance_test

import (
	"context"
	"errors"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type cancelRow struct {
	ID  int64 `orm:"id,pk,noauto"`
	Pad string
}

func (cancelRow) TableName() string { return "iter_cancel_rows" }

// TestIterStopsOnCancelAllBackends: a sequence whose context is cancelled while
// it is ranged yields none of the rows the driver has buffered since, but the
// context's error, and gives its connection back.
func TestIterStopsOnCancelAllBackends(t *testing.T) {
	const total, cancelAt = 3000, 5
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			execAll(t, b.db, "DROP TABLE IF EXISTS iter_cancel_rows")
			t.Cleanup(func() { _, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS iter_cancel_rows") })
			if err := orm.AutoMigrate[cancelRow](t.Context(), b.db); err != nil {
				t.Fatal(err)
			}
			rows := make([]cancelRow, total)
			for i := range rows {
				rows[i] = cancelRow{ID: int64(i + 1), Pad: "x"}
			}
			if err := query.NewRepo[cancelRow](b.db).InsertMany(t.Context(), rows); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			got, after := 0, 0
			var last error
			for _, err := range query.Select[cancelRow](b.db).Iter(ctx) {
				if last != nil {
					t.Fatalf("yielded %v after the error %v", err, last)
				}
				if last = err; err != nil {
					continue
				}
				if got++; got > cancelAt {
					after++
				}
				if got == cancelAt {
					cancel()
				}
			}
			if after > 1 || !errors.Is(last, context.Canceled) {
				t.Errorf("%d rows after the cancel, ending with %v; want at most one, then context.Canceled", after, last)
			}
			if n, err := query.Select[cancelRow](b.db).Count(t.Context()); err != nil || n != total {
				t.Errorf("Count after the cancelled sequence = %d, %v; want %d", n, err, total)
			}
		})
	}
}
