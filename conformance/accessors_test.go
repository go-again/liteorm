package conformance

import (
	"context"
	"database/sql"
	"os"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
)

// TestBackendAccessors_Live: each server backend's accessor hands back the
// driver handle of a session it opened, usable directly, and every other
// backend's accessor refuses that session; a transaction gets none.
func TestBackendAccessors_Live(t *testing.T) {
	ctx := context.Background()
	for _, b := range poolOpeners {
		t.Run(string(b.id), func(t *testing.T) {
			dsn := os.Getenv(b.env)
			if dsn == "" {
				t.Skipf("set %s to run the %s accessor scenario", b.env, b.id)
			}
			db, err := b.open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			_, pg := postgres.Pool(db)
			my, isMy := mysql.SQLDB(db)
			ms, isMs := mssql.SQLDB(db)
			if want := [3]bool{b.id == BackendPostgres, b.id == BackendMySQL || b.id == BackendMariaDB, b.id == BackendMSSQL}; [3]bool{pg, isMy, isMs} != want {
				t.Fatalf("postgres.Pool, mysql.SQLDB, mssql.SQLDB ok = %v, %v, %v; want %v", pg, isMy, isMs, want)
			}
			for _, raw := range []*sql.DB{my, ms} {
				if raw == nil {
					continue
				}
				if err := raw.PingContext(ctx); err != nil {
					t.Fatalf("ping through the accessor: %v", err)
				}
			}
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				_, pgTx := postgres.Pool(tx)
				_, myTx := mysql.SQLDB(tx)
				_, msTx := mssql.SQLDB(tx)
				if pgTx || myTx || msTx {
					t.Errorf("an accessor returned a handle for a transaction: %v, %v, %v", pgTx, myTx, msTx)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
