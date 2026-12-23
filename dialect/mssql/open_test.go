package mssql_test

import (
	"context"
	"database/sql/driver"
	"net/url"
	"os"
	"sync/atomic"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
)

func liveDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the live SQL Server tests")
	}
	return dsn
}

// countingConnector wraps the driver's connector as a tracing one does, down to a
// driver type of its own.
type countingConnector struct {
	driver.Connector
	connects atomic.Int32
}

type wrappedDriver struct{ driver.Driver }

func (c *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.connects.Add(1)
	return c.Connector.Connect(ctx)
}

func (c *countingConnector) Driver() driver.Driver { return wrappedDriver{c.Connector.Driver()} }

// TestOpenConnector_Live: a database opens through a configuration, whose password
// needs no escaping, through a connector with session settings, which hold on a
// reused connection, and through a wrapper around one. SQLDB knows each, and the
// options apply.
func TestOpenConnector_Live(t *testing.T) {
	ctx := t.Context()
	dsn := liveDSN(t)
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		cfg.Password, _ = u.User.Password()
	}
	session, err := mssqldriver.NewConnector(dsn)
	if err != nil {
		t.Fatal(err)
	}
	session.SessionInitSQL = "SET LOCK_TIMEOUT 1234"
	wrapped := &countingConnector{Connector: session}
	for name, c := range map[string]driver.Connector{
		"configuration": mssqldriver.NewConnectorConfig(cfg),
		"session":       session,
		"wrapper":       wrapped,
	} {
		t.Run(name, func(t *testing.T) {
			db, err := mssql.OpenConnector(ctx, c, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			raw, ok := mssql.SQLDB(db)
			if !ok || raw == nil {
				t.Fatal("SQLDB does not know the database")
			}
			if got := raw.Stats().MaxOpenConnections; got != 1 {
				t.Errorf("MaxOpenConnections = %d, want 1", got)
			}
			if name == "configuration" {
				return
			}
			for range 3 {
				var timeout int
				if err := db.QueryRowContext(ctx, "SELECT @@LOCK_TIMEOUT").Scan(&timeout); err != nil || timeout != 1234 {
					t.Fatalf("LOCK_TIMEOUT = %d, %v; want the session setting 1234", timeout, err)
				}
			}
		})
	}
	if wrapped.connects.Load() == 0 {
		t.Error("the wrapper was not asked to connect")
	}
}
