package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type measurement struct {
	ID    int64 `orm:"id,pk,autoincrement"`
	Count uint64
	Ratio float64
	Small float32
	Maybe sql.NullFloat64
}

func (measurement) TableName() string { return "arg_measurements" }

// TestInvalidArgumentsAllBackends: an unsigned integer above math.MaxInt64 and
// a floating-point NaN or infinity are refused with ErrInvalidArgument on every
// backend and every write and read path, and nothing is stored; the largest
// values that fit are stored and read back.
func TestInvalidArgumentsAllBackends(t *testing.T) {
	ctx := context.Background()
	inf := math.Inf(1)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS arg_measurements")
			if err := orm.AutoMigrate[measurement](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			table := orm.NewRepo[measurement](b.db)
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS arg_measurements") })

			refused := func(t *testing.T, path string, err error) {
				t.Helper()
				if !errors.Is(err, liteorm.ErrInvalidArgument) {
					t.Errorf("%s: err = %v, want ErrInvalidArgument", path, err)
				}
			}
			for name, m := range map[string]measurement{
				"uint64 above MaxInt64": {Count: math.MaxInt64 + 1},
				"MaxUint64":             {Count: math.MaxUint64},
				"NaN":                   {Ratio: math.NaN()},
				"+Inf":                  {Ratio: inf},
				"-Inf":                  {Ratio: -inf},
				"float32 NaN":           {Small: float32(math.NaN())},
				"float32 Inf":           {Small: float32(inf)},
				"sql.NullFloat64 NaN":   {Maybe: sql.NullFloat64{Float64: math.NaN(), Valid: true}},
			} {
				t.Run(name, func(t *testing.T) {
					one := m
					refused(t, "Create", table.Create(ctx, &one))
					refused(t, "InsertMany", query.NewRepo[measurement](b.db).InsertMany(ctx, []measurement{{Count: 1}, m}))
					if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
						one := m
						refused(t, "Create in a transaction", orm.NewRepo[measurement](tx).Create(ctx, &one))
						// Refused before it is sent, so the transaction goes on, on
						// Postgres too.
						_, err := query.Select[measurement](tx).Count(ctx)
						return err
					}); err != nil {
						t.Errorf("the transaction after a refused argument: %v", err)
					}
				})
			}
			_, err := query.Select[measurement](b.db).Filter(query.Col[float64]("ratio").Eq(math.NaN())).All(ctx)
			refused(t, "Select", err)
			refused(t, "a pinned handle", b.db.RunPinned(ctx, func(p *liteorm.DB) error {
				return query.NewRepo[measurement](p).InsertMany(ctx, []measurement{{Ratio: inf}})
			}))
			if n, err := query.Select[measurement](b.db).Count(ctx); err != nil || n != 0 {
				t.Fatalf("%d rows stored (err %v), want none", n, err)
			}

			most := measurement{Count: math.MaxInt64, Ratio: math.MaxFloat64 / 10, Small: 1.5, Maybe: sql.NullFloat64{Float64: -0.5, Valid: true}}
			if err := table.Create(ctx, &most); err != nil {
				t.Fatal(err)
			}
			got, err := table.Get(ctx, most.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got != most {
				t.Errorf("read back %+v, want %+v", got, most)
			}
		})
	}
}
