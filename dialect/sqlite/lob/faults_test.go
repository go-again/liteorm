package lob_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

var errInjected = errors.New("injected fault")

// execFaults makes statements of a local database fail on demand. A rule sees
// each executed statement and returns the error to report for it, and whether
// the statement runs before the error is reported.
type execFaults struct {
	mu   sync.Mutex
	rule func(query string) (err error, runFirst bool)
}

func (f *execFaults) set(rule func(query string) (err error, runFirst bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rule = rule
}

func (f *execFaults) check(query string) (error, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rule == nil {
		return nil, false
	}
	return f.rule(query)
}

// failOn fails every statement containing one of subs, without running it.
func (f *execFaults) failOn(subs ...string) {
	f.set(func(q string) (error, bool) {
		for _, s := range subs {
			if strings.Contains(q, s) {
				return errInjected, false
			}
		}
		return nil, false
	})
}

type faultConnector struct {
	driver.Connector
	f *execFaults
}

func (c faultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	ic, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	gc, _ := gosqlite.AsConn(ic)
	return &faultConn{Conn: gc, f: c.f}, nil
}

// faultConn is a gosqlite connection whose ExecContext consults the faults.
type faultConn struct {
	*gosqlite.Conn
	f *execFaults
}

func (c *faultConn) Unwrap() driver.Conn { return c.Conn }

func (c *faultConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ferr, runFirst := c.f.check(q)
	if ferr != nil && !runFirst {
		return nil, ferr
	}
	res, err := c.Conn.ExecContext(ctx, q, args)
	if err == nil && ferr != nil {
		return nil, ferr
	}
	return res, err
}

// openFaulty opens a local file database whose executed statements f can fail.
func openFaulty(t *testing.T) (*liteorm.DB, *execFaults) {
	t.Helper()
	inner, err := gosqlite.NewConnector(gosqlite.BuildDSN(gosqlite.Config{
		Path: filepath.Join(t.TempDir(), "faulty.db"), Pragmas: gosqlite.RecommendedPragmas(), TxLock: "immediate",
	}))
	if err != nil {
		t.Fatal(err)
	}
	f := &execFaults{}
	db := sqlite.WrapNative(&gosqlite.DB{DB: sql.OpenDB(faultConnector{Connector: inner, f: f})})
	t.Cleanup(func() { _ = db.Close() })
	return db, f
}
