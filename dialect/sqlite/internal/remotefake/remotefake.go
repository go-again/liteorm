// Package remotefake is a test double for a remote (quicSQL) SQLite server. It
// is a database/sql connector whose connections forward every statement to a
// local SQLite database (standing in for the server's), so the SQL paths of the
// SQLite subpackages run for real, and which implement the driver-level wire
// operations those subpackages reach through sql.Conn.Raw — large-object
// transfer and changeset capture — in memory. A *sql.DB from Open, wrapped with
// sqlite.WrapDB, is a remote session: sqlite.SQLDB returns its *sql.DB and
// sqlite.Native reports no local database.
package remotefake

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	gosqlite "gosqlite.org"
)

// Server is the in-memory state behind the fake's wire operations, shared by
// every connection of one Open.
type Server struct {
	mu     sync.Mutex
	nextID int64
	blobs  map[string]map[int64][]byte
	calls  []string
	// capturing holds the open connections with a changeset capture running.
	capturing map[*Conn]bool
	// failEndCapture makes EndCapture fail and leave the capture running.
	failEndCapture bool
	// lostCommit is the error of each COMMIT, which the database runs all the same.
	lostCommit error
}

// Capturing reports how many open connections have a changeset capture running.
// A connection that was closed (discarded from the pool) no longer counts.
func (s *Server) Capturing() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.capturing)
}

// FailEndCapture makes every later EndCapture fail, leaving its capture running.
func (s *Server) FailEndCapture() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failEndCapture = true
}

// LoseCommit makes every later COMMIT return err though the database has run it, as when its
// answer is lost on the way.
func (s *Server) LoseCommit(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lostCommit = err
}

// Calls returns the wire operations invoked so far, each formatted as
// "Op(args)", in order.
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Blobs reports the number of large objects held in store.
func (s *Server) Blobs(store string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.blobs[store])
}

func (s *Server) record(format string, args ...any) {
	s.calls = append(s.calls, fmt.Sprintf(format, args...))
}

// Open returns a *sql.DB whose statements run against the SQLite database at
// path, and the Server holding its wire-operation state. Close the *sql.DB when
// done.
func Open(path string) (*sql.DB, *Server, error) {
	dsn := gosqlite.BuildDSN(gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()})
	inner, err := gosqlite.NewConnector(dsn)
	if err != nil {
		return nil, nil, err
	}
	srv := &Server{blobs: map[string]map[int64][]byte{}, capturing: map[*Conn]bool{}}
	return sql.OpenDB(&connector{inner: inner, srv: srv}), srv, nil
}

type connector struct {
	inner driver.Connector
	srv   *Server
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	ic, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &Conn{inner: ic, srv: c.srv}, nil
}

func (c *connector) Driver() driver.Driver { return c.inner.Driver() }

// Conn is one fake remote connection: SQL forwards to the local database, wire
// operations run against the Server.
type Conn struct {
	inner   driver.Conn
	srv     *Server
	capture bool
	inTx    bool
	stale   bool // the transaction can't go on: a request in it got no answer
}

// errStale is the driver's error for a request in a transaction after one that got no
// answer. It has no result code, as nothing that isn't SQLite's answer has.
var errStale = errors.New("liteorm: 400 Bad Request: invalid or expired baton")

// answered returns err, the error of a statement under ctx, as the driver gives it. The driver
// learns how to go on with a transaction from each answer, so it can't when the end of ctx cut
// one off, and an answer in a transaction has only the codes that the server has a name for.
func (c *Conn) answered(ctx context.Context, err error) error {
	if err == nil || !c.inTx {
		return err
	}
	if ctx.Err() != nil {
		c.stale = true
	}
	if e, ok := errors.AsType[*gosqlite.Error](err); ok {
		return &txError{msg: e.Error(), code: namedCode(e.ExtendedCode())}
	}
	return err
}

// txError is SQLite's error for a statement in a transaction.
type txError struct {
	msg  string
	code int
}

func (e *txError) Error() string     { return e.msg }
func (e *txError) Code() int         { return e.code & 0xff }
func (e *txError) ExtendedCode() int { return e.code }

// namedCode returns the extended result code ext if the server has a name for it, and its
// primary code otherwise.
func namedCode(ext int) int {
	switch ext {
	case 2067, 1555, 787, 1299, 275: // UNIQUE, PRIMARY KEY, FOREIGN KEY, NOT NULL, CHECK
		return ext
	}
	return ext & 0xff
}

// tx is a transaction of a Conn. The server rolls a stale one back itself.
type tx struct {
	driver.Tx
	c *Conn
}

func (t tx) Commit() error {
	err := t.end(t.Tx.Commit)
	t.c.srv.mu.Lock()
	defer t.c.srv.mu.Unlock()
	return cmp.Or(err, t.c.srv.lostCommit)
}

func (t tx) Rollback() error { return t.end(t.Tx.Rollback) }

func (t tx) end(finish func() error) error {
	stale := t.c.stale
	t.c.inTx, t.c.stale = false, false
	if stale {
		_ = t.Tx.Rollback()
		return errStale
	}
	return finish()
}

func (c *Conn) Prepare(query string) (driver.Stmt, error) { return c.inner.Prepare(query) }
func (c *Conn) Close() error {
	c.srv.mu.Lock()
	delete(c.srv.capturing, c)
	c.srv.mu.Unlock()
	return c.inner.Close()
}
func (c *Conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *Conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	inner, err := c.inner.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx = true
	return tx{Tx: inner, c: c}, nil
}

func (c *Conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.inner.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *Conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.stale {
		return nil, errStale
	}
	res, err := c.inner.(driver.ExecerContext).ExecContext(ctx, query, wireArgs(args))
	return res, c.answered(ctx, err)
}

func (c *Conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.stale {
		return nil, errStale
	}
	rows, err := c.inner.(driver.QueryerContext).QueryContext(ctx, query, wireArgs(args))
	return rows, c.answered(ctx, err)
}

// wireArgs returns args as they arrive over the wire, which knows no nil byte slice, no time
// and no text that isn't UTF-8: on the server they are an empty blob, a text in the form of
// RFC 3339, and a text with a replacement character for each byte that is none.
func wireArgs(args []driver.NamedValue) []driver.NamedValue {
	args = slices.Clone(args)
	for i, a := range args {
		switch v := a.Value.(type) {
		case []byte:
			if v == nil {
				args[i].Value = []byte{}
			}
		case time.Time:
			args[i].Value = v.Format(time.RFC3339Nano)
		case string:
			args[i].Value = string([]rune(v))
		}
	}
	return args
}

func (c *Conn) CheckNamedValue(nv *driver.NamedValue) error {
	if ch, ok := c.inner.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

// BlobProvision records the store's provisioning options.
func (c *Conn) BlobProvision(_ context.Context, store string, chunk int, compress string, dedup bool) error {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("BlobProvision(%s,%d,%q,%t)", store, chunk, compress, dedup)
	if c.srv.blobs[store] == nil {
		c.srv.blobs[store] = map[int64][]byte{}
	}
	return nil
}

// BlobCreate allocates an empty object in store.
func (c *Conn) BlobCreate(_ context.Context, store string) (int64, error) {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.nextID++
	id := c.srv.nextID
	c.srv.record("BlobCreate(%s)=%d", store, id)
	if c.srv.blobs[store] == nil {
		c.srv.blobs[store] = map[int64][]byte{}
	}
	c.srv.blobs[store][id] = nil
	return id, nil
}

// BlobWrite writes r as the object's content from offset 0.
func (c *Conn) BlobWrite(_ context.Context, store string, id int64, r io.Reader) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("BlobWrite(%s,%d)", store, id)
	old, ok := c.srv.blobs[store][id]
	if !ok {
		return 0, errors.New("liteorm: no such object")
	}
	if len(old) > len(data) {
		data = append(data, old[len(data):]...)
	}
	c.srv.blobs[store][id] = data
	return int64(len(data)), nil
}

// BlobRead returns the object's content.
func (c *Conn) BlobRead(_ context.Context, store string, id int64) ([]byte, error) {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("BlobRead(%s,%d)", store, id)
	data, ok := c.srv.blobs[store][id]
	if !ok {
		return nil, errors.New("liteorm: no such object")
	}
	return bytes.Clone(data), nil
}

// BlobSize returns the object's length.
func (c *Conn) BlobSize(_ context.Context, store string, id int64) (int64, error) {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("BlobSize(%s,%d)", store, id)
	return int64(len(c.srv.blobs[store][id])), nil
}

// BlobDelete removes the object.
func (c *Conn) BlobDelete(_ context.Context, store string, id int64) error {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("BlobDelete(%s,%d)", store, id)
	delete(c.srv.blobs[store], id)
	return nil
}

// StartCapture begins a (fake) changeset capture on this connection.
func (c *Conn) StartCapture(_ context.Context, tables []string) error {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("StartCapture(%v)", tables)
	c.capture = true
	c.srv.capturing[c] = true
	return nil
}

// CaptureChangeset returns a placeholder changeset.
func (c *Conn) CaptureChangeset(context.Context) ([]byte, error) {
	if !c.capture {
		return nil, errors.New("liteorm: no capture in progress")
	}
	return []byte("changeset"), nil
}

// EndCapture ends the capture. Like a call over the wire, it fails without
// reaching the server when ctx is done.
func (c *Conn) EndCapture(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	c.srv.record("EndCapture")
	if c.srv.failEndCapture {
		return errors.New("liteorm: end capture failed")
	}
	c.capture = false
	delete(c.srv.capturing, c)
	return nil
}
