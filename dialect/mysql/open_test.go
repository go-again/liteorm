package mysql_test

import (
	"os"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mysql"
)

// TestOpenConfig_Live: a configuration with the options LiteORM depends on turned
// off opens a database that has them, on MySQL and MariaDB, with the capabilities
// Open finds, and keeps its own values.
func TestOpenConfig_Live(t *testing.T) {
	ran := false
	for _, env := range []string{"LITEORM_MYSQL_DSN", "LITEORM_MARIADB_DSN"} {
		dsn := os.Getenv(env)
		if dsn == "" {
			continue
		}
		ran = true
		t.Run(env, func(t *testing.T) {
			ctx := t.Context()
			cfg, err := mysqldriver.ParseDSN(dsn)
			if err != nil {
				t.Fatal(err)
			}
			cfg.ClientFoundRows, cfg.ParseTime, cfg.Loc = false, false, nil
			db, err := mysql.OpenConfig(ctx, cfg, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if cfg.ClientFoundRows || cfg.ParseTime || cfg.Loc != nil {
				t.Error("OpenConfig changed the caller's configuration")
			}
			byDSN, err := mysql.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = byDSN.Close() }()
			if db.Dialect() != byDSN.Dialect() {
				t.Errorf("OpenConfig found the dialect %+v, Open %+v", db.Dialect(), byDSN.Dialect())
			}
			if raw, ok := mysql.SQLDB(db); !ok || raw.Stats().MaxOpenConnections != 1 {
				t.Errorf("SQLDB = %v, %v; want a pool of one connection", raw, ok)
			}
			// One connection, so the temporary table is there for every statement.
			for _, stmt := range []string{"CREATE TEMPORARY TABLE open_config_rows (id INT, at DATETIME)", "INSERT INTO open_config_rows VALUES (1, '2026-01-02 03:04:05')"} {
				if _, err := db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			res, err := db.ExecContext(ctx, "UPDATE open_config_rows SET id = 1")
			if err != nil || res.RowsAffected() != 1 {
				t.Errorf("an update that changes nothing = %v, %v; want the matched row counted", res, err)
			}
			var at any
			if err := db.QueryRowContext(ctx, "SELECT at FROM open_config_rows").Scan(&at); err != nil {
				t.Fatal(err)
			}
			if _, text := at.([]byte); text {
				t.Errorf("a DATETIME reads as text %s, want a time", at)
			}
		})
	}
	if !ran {
		t.Skip("set LITEORM_MYSQL_DSN or LITEORM_MARIADB_DSN to run the live tests")
	}
}
