package conformance_test

import (
	"context"
	"os"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/query"
)

// lastQuery records the text of the last statement run.
type lastQuery struct{ sql string }

func (o *lastQuery) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}
func (o *lastQuery) AfterQuery(_ context.Context, e *liteorm.QueryEvent) { o.sql = e.SQL }

// TestCountIsBigintOnMSSQL: every count the builder renders is a BIGINT on SQL
// Server, whose COUNT is an INT that fails past 2^31 rows, and scans into an
// int64.
func TestCountIsBigintOnMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server count test")
	}
	ctx := context.Background()
	o := &lastQuery{}
	db, err := mssql.Open(ctx, dsn, liteorm.WithObserver(o))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	setupQPItems(t, liveDB{db: db})
	sqlDB, ok := mssql.SQLDB(db)
	if !ok {
		t.Fatal("no *sql.DB behind the SQL Server handle")
	}

	grp := query.Col[int64]("grp")
	type counted struct{ N int64 }
	into := func(e query.Expr) func() (int64, error) {
		return func() (int64, error) {
			rows, err := query.Into[qpItem, counted](ctx, query.Select[qpItem](db), e)
			if err != nil {
				return 0, err
			}
			return rows[0].N, nil
		}
	}
	for _, c := range []struct {
		name string
		run  func() (int64, error)
		want int64
	}{
		{"Count", func() (int64, error) { return query.Select[qpItem](db).Count(ctx) }, 5},
		{"Count of a DISTINCT", func() (int64, error) { return query.Select[qpItem](db).Project("grp").Distinct().Count(ctx) }, 3},
		{"CountCol", func() (int64, error) { return query.CountCol(ctx, query.Select[qpItem](db), grp) }, 5},
		{"CountAs", into(query.CountAs(grp, "n")), 5},
		{"WindowCount", into(query.WindowCount(grp).Over(query.NewWindow(), "n")), 5},
	} {
		if n, err := c.run(); err != nil || n != c.want {
			t.Errorf("%s = %d, %v; want %d", c.name, n, err, c.want)
			continue
		}
		rows, err := sqlDB.QueryContext(ctx, o.sql)
		if err != nil {
			t.Fatalf("%s: %s: %v", c.name, o.sql, err)
		}
		types, err := rows.ColumnTypes()
		_ = rows.Close()
		if err != nil || types[0].DatabaseTypeName() != "BIGINT" {
			t.Errorf("%s: %s returns %v, %v; want BIGINT", c.name, o.sql, types, err)
		}
	}
}
