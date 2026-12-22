package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/gen"
	"liteorm.org/query"
)

// gdPrice is the struct gen.FromDB derives for gd_prices, with a key the caller
// sets.
type gdPrice struct {
	ID     int64  `db:"id,noauto"`
	Amount string `db:"amount"`
}

func (gdPrice) TableName() string { return "gd_prices" }

// TestGeneratedDecimalColumn: a NUMERIC column generates a string field, and a
// value with more digits than a float64 holds round-trips through it on every
// backend that stores exact decimals (SQLite stores a REAL).
func TestGeneratedDecimalColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS gd_prices",
				"CREATE TABLE gd_prices (id BIGINT NOT NULL PRIMARY KEY, amount NUMERIC(24,4) NOT NULL)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS gd_prices") })

			models, err := gen.FromDB(ctx, b.db, "gd_prices")
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []gen.Field{{GoName: "ID", Column: "id", GoType: "int64"}, {GoName: "Amount", Column: "amount", GoType: "string"}} {
				if !slices.Contains(models[0].Fields, f) {
					t.Errorf("fields = %+v, want %+v among them", models[0].Fields, f)
				}
			}

			amount := "12345678901234567890.1234"
			if b.id == conformance.BackendSQLite {
				amount = "19.75"
			}
			if err := query.NewRepo[gdPrice](b.db).Insert(ctx, &gdPrice{ID: 1, Amount: amount}); err != nil {
				t.Fatal(err)
			}
			col := query.Col[string]("amount")
			got, err := query.Select[gdPrice](b.db).Filter(col.Eq(amount)).First(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got.Amount != amount {
				t.Errorf("amount = %q, want %q", got.Amount, amount)
			}
		})
	}
}
