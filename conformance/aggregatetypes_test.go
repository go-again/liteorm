package conformance_test

import (
	"context"
	"math"
	"testing"

	"liteorm.org/query"
)

type tallyRow struct {
	ID    int64
	Grp   int32
	Big   int32
	Ratio float64
}

func (tallyRow) TableName() string { return "tally_rows" }

// TestIntegerAggregatesAllBackends: the average of an integer column has its
// fraction and the sum of a 32-bit one does not overflow, as a terminal, grouped
// and over a window.
func TestIntegerAggregatesAllBackends(t *testing.T) {
	ctx := context.Background()
	const big = 2_000_000_000
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS tally_rows",
				"CREATE TABLE tally_rows (id INTEGER NOT NULL PRIMARY KEY, grp INT NOT NULL, big INT NOT NULL, ratio FLOAT NOT NULL)",
				"INSERT INTO tally_rows (id, grp, big, ratio) VALUES (1, 1, 2000000000, 0.5), (2, 1, 2000000000, 1.0), (3, 2, 2000000000, 0.5), (4, 2, 2000000000, 1.0), (5, 3, 2000000000, 0.5)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS tally_rows") })
			sel := func() *query.SelectBuilder[tallyRow] { return query.Select[tallyRow](b.db) }
			near := func(name string, got, want float64, err error) {
				t.Helper()
				if err != nil || math.Abs(got-want) > 1e-9 {
					t.Errorf("%s = %v, %v; want %v", name, got, err, want)
				}
			}

			avg, err := query.Avg(ctx, sel(), query.Col[int32]("grp"))
			near("Avg(grp)", avg, 1.8, err)
			avg, err = query.Avg(ctx, sel(), query.Col[float64]("ratio"))
			near("Avg(ratio)", avg, 0.7, err)
			sum, err := query.Sum(ctx, sel(), query.Col[int64]("big"))
			if err != nil || sum != 5*big {
				t.Errorf("Sum(big) = %d, %v; want %d", sum, err, int64(5*big))
			}
			ratio, err := query.Sum(ctx, sel(), query.Col[float64]("ratio"))
			near("Sum(ratio)", ratio, 3.5, err)

			type totals struct {
				Mean  float64
				Total int64
			}
			grp, large := query.Col[int32]("grp"), query.Col[int32]("big")
			rows, err := query.Into[tallyRow, totals](ctx, sel(), query.AvgAs(grp, "mean"), query.SumAs(large, "total"))
			if err != nil || len(rows) != 1 {
				t.Fatalf("Into = %+v, %v", rows, err)
			}
			near("AvgAs(grp)", rows[0].Mean, 1.8, nil)
			if rows[0].Total != 5*big {
				t.Errorf("SumAs(big) = %d, want %d", rows[0].Total, int64(5*big))
			}
			rows, err = query.Into[tallyRow, totals](ctx, sel(),
				query.WindowAvg(grp).Over(query.NewWindow(), "mean"), query.WindowSum(large).Over(query.NewWindow(), "total"))
			if err != nil || len(rows) != 5 {
				t.Fatalf("windowed Into = %+v, %v", rows, err)
			}
			near("WindowAvg(grp)", rows[4].Mean, 1.8, nil)
			if rows[4].Total != 5*big {
				t.Errorf("WindowSum(big) = %d, want %d", rows[4].Total, int64(5*big))
			}
		})
	}
}
