package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// valueServer opens connections whose every query returns one row holding
// value, in a column named v. The driver reuses the bytes it returns, as
// drivers may once the row is scanned.
type valueServer struct{ value driver.Value }

func (s *valueServer) Connect(context.Context) (driver.Conn, error) { return valueConn{s}, nil }
func (*valueServer) Driver() driver.Driver                          { return nil }

type valueConn struct{ s *valueServer }

func (valueConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no statements") }
func (valueConn) Close() error                        { return nil }
func (c valueConn) Begin() (driver.Tx, error)         { return nil, errors.New("no transactions") }

func (c valueConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	v := c.s.value
	if b, ok := v.([]byte); ok {
		v = append([]byte(nil), b...)
	}
	return &valueRow{value: v}, nil
}

type valueRow struct {
	value driver.Value
	read  bool
}

func (*valueRow) Columns() []string { return []string{"v"} }
func (r *valueRow) Close() error {
	if b, ok := r.value.([]byte); ok {
		clear(b)
	}
	return nil
}

func (r *valueRow) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.value
	return nil
}

// blob is a byte-slice type of the program's own.
type blob []byte

// selfScanned is a byte-slice type that scans itself, NULL included.
type selfScanned []byte

func (s *selfScanned) Scan(src any) error {
	if src == nil {
		*s = selfScanned("was NULL")
		return nil
	}
	*s = selfScanned("was set")
	return nil
}

// TestNullIntoNamedBytes: NULL reads into a named byte-slice type as the nil
// slice, which database/sql gives only a []byte. A value reads as database/sql
// reads it: bytes as a copy of them, and a string, a time or a number as an
// error, as database/sql has it; a type that scans itself, and sql.RawBytes, are left
// to database/sql.
func TestNullIntoNamedBytes(t *testing.T) {
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, c := range []struct {
		name  string
		value driver.Value
		dest  any
		want  any // the value dest points to; nil: an error
	}{
		{"NULL into net.IP", nil, &net.IP{1}, net.IP(nil)},
		{"NULL into net.HardwareAddr", nil, &net.HardwareAddr{1}, net.HardwareAddr(nil)},
		{"NULL into json.RawMessage", nil, &json.RawMessage{'1'}, json.RawMessage(nil)},
		{"NULL into a program's type", nil, &blob{1}, blob(nil)},
		{"NULL into []byte", nil, &[]byte{1}, []byte(nil)},
		{"NULL into *net.IP", nil, new(*net.IP), (*net.IP)(nil)},
		{"NULL into a self-scanned type", nil, new(selfScanned), selfScanned("was NULL")},
		{"NULL into sql.RawBytes", nil, &sql.RawBytes{1}, sql.RawBytes(nil)},
		{"bytes into net.IP", []byte{10, 0, 0, 9}, new(net.IP), net.IP{10, 0, 0, 9}},
		{"bytes into a program's type", []byte("x"), new(blob), blob("x")},
		{"bytes into a self-scanned type", []byte("x"), new(selfScanned), selfScanned("was set")},
		{"string into net.IP", "10.0.0.9", new(net.IP), nil},
		{"time into json.RawMessage", at, new(json.RawMessage), nil},
		{"number into a program's type", int64(1), new(blob), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := sql.OpenDB(&valueServer{value: c.value})
			t.Cleanup(func() { _ = db.Close() })
			rows, err := NewPool(db, Config{Dialect: sqlgen.SQLite}).QueryContext(t.Context(), "SELECT v")
			if err != nil {
				t.Fatal(err)
			}
			if !rows.Next() {
				t.Fatalf("no row: %v", rows.Err())
			}
			err = rows.Scan(c.dest)
			_ = rows.Close()
			got := reflect.ValueOf(c.dest).Elem().Interface()
			if c.want == nil {
				if typ := reflect.TypeOf(c.dest).Elem().String(); err == nil || !strings.Contains(err.Error(), typ) {
					t.Errorf("Scan = %#v, %v; want an error naming %s", got, err, typ)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("Scan = %#v, %v; want %#v", got, err, c.want)
			}
		})
	}
}
