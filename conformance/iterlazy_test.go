package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/query"
)

// singleConnBackends opens each configured backend with a pool of one connection
// and the given options.
func singleConnBackends(t *testing.T, opts ...liteorm.Option) []liveDB {
	t.Helper()
	opts = append(opts, liteorm.WithPool(1, 1, 0))
	var out []liveDB
	for _, b := range []struct {
		id   conformance.BackendID
		dsn  string
		open func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error)
	}{
		{conformance.BackendSQLite, filepath.Join(t.TempDir(), "one.db"), sqlite.Open},
		{conformance.BackendPostgres, os.Getenv("LITEORM_PG_DSN"), postgres.Open},
		{conformance.BackendMySQL, os.Getenv("LITEORM_MYSQL_DSN"), mysql.Open},
		{conformance.BackendMSSQL, os.Getenv("LITEORM_MSSQL_DSN"), mssql.Open},
	} {
		if b.dsn == "" {
			continue
		}
		db, err := b.open(context.Background(), b.dsn, opts...)
		if err != nil {
			t.Fatalf("open %s: %v", b.id, err)
		}
		out = append(out, liveDB{id: b.id, db: db})
	}
	return out
}

// closeWithin closes db, failing if a connection still held keeps it from
// closing.
func closeWithin(t *testing.T, db *liteorm.DB) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- db.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Close is blocked by a connection still in use")
	}
}

// TestIterHoldsNoConnectionUntilRanged: with one connection in the pool,
// sequences that are built and dropped, or left early, leave it free.
func TestIterHoldsNoConnectionUntilRanged(t *testing.T) {
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			setupQPItems(t, b)
			seq := query.Select[qpItem](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).Iter(ctx)
			for range 5 {
				_ = query.Select[qpItem](b.db).Iter(ctx)
			}
			if n := qpCount(t, b.db); n != 5 {
				t.Fatalf("count = %d, want 5", n)
			}
			for it, err := range seq {
				if err != nil || it.ID != 1 {
					t.Fatalf("first row = %+v, %v", it, err)
				}
				break
			}
			if n := qpCount(t, b.db); n != 5 {
				t.Fatalf("count after an early break = %d, want 5", n)
			}
			var ids []qpItem
			for it, err := range seq { // a second range runs the query again
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, it)
			}
			if len(ids) != 5 {
				t.Errorf("the second range read %d rows, want 5", len(ids))
			}
		})
	}
}
