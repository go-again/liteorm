package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

// otherConnector stands in for another database/sql driver; it never connects.
type otherConnector struct{}

func (otherConnector) Connect(context.Context) (driver.Conn, error) { return nil, errors.New("no") }
func (otherConnector) Driver() driver.Driver                        { return otherDriver{} }

type otherDriver struct{}

func (otherDriver) Open(string) (driver.Conn, error) { return nil, errors.New("no") }

// TestSQLDB: SQLDB hands back the *sql.DB of a MySQL session and refuses a
// database/sql session over another driver. Neither connects.
func TestSQLDB(t *testing.T) {
	cfg, err := mysqldriver.ParseDSN("root:pw@tcp(127.0.0.1:1)/x")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := mysqldriver.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw := sql.OpenDB(conn)
	db := sqladapter.Open(raw, sqlgen.MySQL, normalizeError)
	defer func() { _ = db.Close() }()
	if got, ok := SQLDB(db); !ok || got != raw {
		t.Errorf("SQLDB(mysql session) = %p, %v; want %p, true", got, ok, raw)
	}
	other := sqladapter.Open(sql.OpenDB(otherConnector{}), sqlgen.MySQL, nil)
	defer func() { _ = other.Close() }()
	if got, ok := SQLDB(other); ok {
		t.Errorf("SQLDB(session over another driver) = %p, true; want false", got)
	}
	if _, ok := SQLDB(liteorm.New(nil, sqlgen.MySQL)); ok {
		t.Error("SQLDB(session with no database/sql pool) = true; want false")
	}
}
