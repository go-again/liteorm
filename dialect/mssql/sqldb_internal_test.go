package mssql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"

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

// TestSQLDB: SQLDB hands back the *sql.DB of a session this package opened,
// whatever driver its connector reports, and refuses a session another package
// made, even one over the SQL Server driver. None connects.
func TestSQLDB(t *testing.T) {
	c, err := mssqldriver.NewConnector("sqlserver://sa:pw@127.0.0.1:1?database=x")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]*sql.DB{"driver": sql.OpenDB(c), "wrapped connector": sql.OpenDB(otherConnector{})} {
		db := liteorm.New(newPool(raw, guids{}), sqlgen.MSSQL)
		if got, ok := SQLDB(db); !ok || got != raw {
			t.Errorf("SQLDB(%s) = %p, %v; want %p, true", name, got, ok, raw)
		}
		_ = db.Close()
	}
	other := sqladapter.Open(sql.OpenDB(c), sqlgen.MSSQL, nil)
	defer func() { _ = other.Close() }()
	if got, ok := SQLDB(other); ok {
		t.Errorf("SQLDB(session of another package) = %p, true; want false", got)
	}
	if _, ok := SQLDB(liteorm.New(nil, sqlgen.MSSQL)); ok {
		t.Error("SQLDB(session with no database/sql pool) = true; want false")
	}
}

// TestOpenConnector: OpenConnector connects through the connector it is given and
// returns its error, and refuses none.
func TestOpenConnector(t *testing.T) {
	if _, err := OpenConnector(t.Context(), otherConnector{}); err == nil || err.Error() != "no" {
		t.Errorf("OpenConnector = %v, want the connector's error", err)
	}
	if _, err := OpenConnector(t.Context(), nil); err == nil {
		t.Error("OpenConnector(nil) succeeded")
	}
}
