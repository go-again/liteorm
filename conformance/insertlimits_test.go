package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type limitNarrow struct{ N int64 }

func (limitNarrow) TableName() string { return "insert_limit_narrow" }

type limitWide struct {
	ID                     int64
	A, B, C, D, E, F, G, H string
}

func (limitWide) TableName() string { return "insert_limit_wide" }

// TestBulkInsertAtDialectLimitsAllBackends: a bulk insert larger than one
// statement holds goes in whole, in batches filled up to the dialect's cap: of
// bind arguments for a wide row, of rows for a one-column one.
func TestBulkInsertAtDialectLimitsAllBackends(t *testing.T) {
	ctx := context.Background()
	const narrow, wide = 12000, 2600
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS insert_limit_narrow", "DROP TABLE IF EXISTS insert_limit_wide")
			t.Cleanup(func() {
				execAll(t, b.db, "DROP TABLE IF EXISTS insert_limit_narrow", "DROP TABLE IF EXISTS insert_limit_wide")
			})
			if err := orm.AutoMigrateAll(ctx, b.db, []any{limitNarrow{}, limitWide{}}); err != nil {
				t.Fatal(err)
			}
			// In a transaction, where every backend inserts with VALUES.
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				rows := make([]limitNarrow, narrow)
				for i := range rows {
					rows[i].N = int64(i)
				}
				if err := query.NewRepo[limitNarrow](tx).InsertMany(ctx, rows); err != nil {
					return err
				}
				vs := make([]*limitWide, wide)
				for i := range vs {
					vs[i] = &limitWide{A: "a", H: "h"}
				}
				return orm.NewRepo[limitWide](tx).CreateInBatches(ctx, vs, 0)
			})
			if err != nil {
				t.Fatal(err)
			}
			if n, err := query.CountCol(ctx, query.Select[limitNarrow](b.db), query.Col[int64]("n")); err != nil || n != narrow {
				t.Errorf("one column: %d rows, %v; want %d", n, err, narrow)
			}
			if n, err := query.Select[limitWide](b.db).Count(ctx); err != nil || n != wide {
				t.Errorf("nine columns: %d rows, %v; want %d", n, err, wide)
			}
		})
	}
}
