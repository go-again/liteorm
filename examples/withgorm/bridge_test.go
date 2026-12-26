package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
)

// A program asks GORM for its *sql.DB, for a health check or a statement of its own.
func TestGormHandsOutItsDB(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *liteorm.DB, err error) {
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		g, err := openGORM(db)
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, err := g.DB()
		if err != nil {
			t.Fatalf("DB: %v", err)
		}
		var one int
		if err := sqlDB.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
			t.Errorf("SELECT 1 on it: %d, %v", one, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
		check(t, db, err)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("LITEORM_PG_DSN")
		if dsn == "" {
			t.Skip("set LITEORM_PG_DSN to run on Postgres")
		}
		db, err := postgres.Open(ctx, dsn)
		check(t, db, err)
	})
}
