package mssql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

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

// TestSQLDB: SQLDB hands back the *sql.DB of a SQL Server session and refuses
// a database/sql session over another driver. Neither connects.
func TestSQLDB(t *testing.T) {
	raw, err := sql.Open("sqlserver", "sqlserver://sa:pw@127.0.0.1:1?database=x")
	if err != nil {
		t.Fatal(err)
	}
	db := liteorm.New(sqladapter.NewPool(raw, sqladapter.Config{Dialect: sqlgen.MSSQL, Normalize: normalizeError}), sqlgen.MSSQL)
	defer func() { _ = db.Close() }()
	if got, ok := SQLDB(db); !ok || got != raw {
		t.Errorf("SQLDB(SQL Server session) = %p, %v; want %p, true", got, ok, raw)
	}
	other := sqladapter.Open(sql.OpenDB(otherConnector{}), sqlgen.MSSQL, nil)
	defer func() { _ = other.Close() }()
	if got, ok := SQLDB(other); ok {
		t.Errorf("SQLDB(session over another driver) = %p, true; want false", got)
	}
	if _, ok := SQLDB(liteorm.New(nil, sqlgen.MSSQL)); ok {
		t.Error("SQLDB(session with no database/sql pool) = true; want false")
	}
}
