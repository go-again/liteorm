package conformance_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
)

// TestPermissionErrorsAllServers: on every server backend, a statement the user
// has no permission for fails with ErrPermission, and a login with a wrong
// password or an unknown user fails with ErrAuthentication from Open. Neither is retryable.
func TestPermissionErrorsAllServers(t *testing.T) {
	const password = "Limited123!"
	ctx := context.Background()
	asURL := func(dsn, user, password string) string {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.User = url.UserPassword(user, password)
		return u.String()
	}
	asMySQL := func(dsn, user, password string) string {
		return user + ":" + password + dsn[strings.LastIndex(dsn, "@"):]
	}
	mysqlSetup := []string{"CREATE USER $u IDENTIFIED BY '" + password + "'", "GRANT SELECT (id) ON permission_rows TO $u"}
	for _, b := range []struct {
		id     conformance.BackendID
		env    string
		open   func(context.Context, string, ...liteorm.Option) (*liteorm.DB, error)
		as     func(dsn, user, password string) string
		dbName string
		setup  []string // $u is the user
		drop   []string
	}{
		{conformance.BackendPostgres, "LITEORM_PG_DSN", postgres.Open, asURL, "SELECT current_database()",
			[]string{"CREATE ROLE $u LOGIN PASSWORD '" + password + "'", "GRANT SELECT (id) ON permission_rows TO $u"},
			[]string{"DROP ROLE IF EXISTS $u"}},
		{conformance.BackendMySQL, "LITEORM_MYSQL_DSN", mysql.Open, asMySQL, "SELECT DATABASE()", mysqlSetup, []string{"DROP USER IF EXISTS $u"}},
		{conformance.BackendMariaDB, "LITEORM_MARIADB_DSN", mysql.Open, asMySQL, "SELECT DATABASE()", mysqlSetup, []string{"DROP USER IF EXISTS $u"}},
		{conformance.BackendMSSQL, "LITEORM_MSSQL_DSN", mssql.Open, asURL, "SELECT DB_NAME()",
			[]string{"CREATE LOGIN $u WITH PASSWORD = '" + password + "'", "CREATE USER $u FOR LOGIN $u", "GRANT SELECT ON permission_rows(id) TO $u"},
			[]string{"DROP USER IF EXISTS $u", "IF SUSER_ID('$u') IS NOT NULL DROP LOGIN $u"}},
	} {
		t.Run(string(b.id), func(t *testing.T) {
			dsn := os.Getenv(b.env)
			if dsn == "" {
				t.Skipf("set %s to run the %s permission scenario", b.env, b.id)
			}
			admin, err := b.open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			// Users belong to the server, so the name carries the database's.
			var user string
			if err := admin.QueryRow(ctx, b.dbName).Scan(&user); err != nil {
				t.Fatal(err)
			}
			user += "_limited"
			run := func(stmts ...string) {
				t.Helper()
				for i, s := range stmts {
					stmts[i] = strings.ReplaceAll(s, "$u", user)
				}
				execAll(t, admin, stmts...)
			}
			clean := func() { run(append([]string{"DROP TABLE IF EXISTS permission_rows"}, b.drop...)...) }
			clean()
			t.Cleanup(func() { clean(); _ = admin.Close() })
			run("CREATE TABLE permission_rows (id INT NOT NULL, secret INT)")
			run(b.setup...)

			limited, err := b.open(ctx, b.as(dsn, user, password))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = limited.Close() }() // before the cleanup, which drops the user
			execAll(t, limited, "SELECT id FROM permission_rows")
			for _, stmt := range []string{
				"SELECT secret FROM permission_rows",
				"INSERT INTO permission_rows (id) VALUES (1)",
				"CREATE TABLE permission_rows_2 (id INT)",
				"CREATE DATABASE permission_db",
			} {
				_, err := limited.Exec(ctx, stmt)
				if !errors.Is(err, liteorm.ErrPermission) || errors.Is(err, liteorm.ErrAuthentication) || liteorm.IsRetryable(err) {
					t.Errorf("%s = %v, want ErrPermission, not retryable", stmt, err)
				}
			}
			if b.id == conformance.BackendMSSQL {
				// A denied server view reports two errors, and the driver the last.
				if err := limited.QueryRow(ctx, "SELECT COUNT(*) FROM sys.dm_os_wait_stats").Scan(new(int)); !errors.Is(err, liteorm.ErrPermission) {
					t.Errorf("a server view = %v, want ErrPermission", err)
				}
				other := user + "_other"
				dropOther := "IF DB_ID('" + other + "') IS NOT NULL DROP DATABASE " + other
				run(dropOther, "CREATE DATABASE "+other)
				defer run(dropOther)
				if _, err := limited.Exec(ctx, "SELECT * FROM "+other+".sys.tables"); !errors.Is(err, liteorm.ErrPermission) {
					t.Errorf("a database without a user = %v, want ErrPermission", err)
				}
			}
			for what, bad := range map[string]string{
				"wrong password": b.as(dsn, user, "Wrong123!"),
				"unknown user":   b.as(dsn, user+"_none", password),
			} {
				db, err := b.open(ctx, bad)
				if err == nil {
					_ = db.Close()
				}
				if !errors.Is(err, liteorm.ErrAuthentication) || errors.Is(err, liteorm.ErrPermission) || liteorm.IsRetryable(err) {
					t.Errorf("Open with a %s = %v, want ErrAuthentication, not retryable", what, err)
				}
			}
		})
	}
}
