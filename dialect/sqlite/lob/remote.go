package lob

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"reflect"
	"strings"

	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
)

// This file gives the whole-object large-object operations a remote (quicSQL)
// path. A remote session has no local *gosqlite.DB, so the blobstore engine runs
// on the server; the client ships whole objects. The streaming handle API
// (OpenWriter/Read/Truncate, which return io.WriterAt/ReaderAt) stays local — over the
// wire, large objects transfer whole (WriteFrom / ReadAll), which is the network-
// friendly form. The quicSQL driver conn implements blobConn (reached via
// sql.Conn.Raw); this package never imports the driver.

type blobConn interface {
	BlobProvision(ctx context.Context, store string, chunk int, compress string, dedup bool) error
	BlobCreate(ctx context.Context, store string) (int64, error)
	BlobWrite(ctx context.Context, store string, id int64, r io.Reader) (int64, error)
	BlobRead(ctx context.Context, store string, id int64) ([]byte, error)
	BlobSize(ctx context.Context, store string, id int64) (int64, error)
	BlobDelete(ctx context.Context, store string, id int64) error
}

// remoteOf returns the *sql.DB of a remote (quicSQL) SQLite session. Sessions on
// other dialects are not remote SQLite even when database/sql backs them.
func remoteOf(sess liteorm.Session) (*sql.DB, bool) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false
	}
	return sqlite.SQLDB(sess)
}

// withBlob runs fn against the blob-capable driver conn of a fresh pooled
// connection.
func withBlob(ctx context.Context, db *sql.DB, fn func(blobConn) error) error {
	return sqlite.WithRemoteConn(ctx, db, sqlite.ErrUnsupportedBackend, fn)
}

// ReadAll returns the entire content of the row's large-object field. It is the
// whole-object counterpart of Read (which returns a streaming reader) and the
// form that works over a remote quicSQL session. A never-written field returns
// ErrNotAllocated.
func ReadAll[T any](ctx context.Context, sess liteorm.Session, row *T, field string) ([]byte, error) {
	b, err := bind[T](field)
	if err != nil {
		return nil, err
	}
	id := reflect.ValueOf(row).Elem().FieldByIndex(b.lf.Index).Int()
	if id == 0 {
		return nil, ErrNotAllocated
	}
	st, err := resolveStore(sess, b)
	if err != nil {
		return nil, err
	}
	return st.readAll(ctx, id)
}

// remoteStore is a column's object store on the server of a remote session.
// Every operation runs on a fresh pooled connection's blob-capable driver conn;
// objects take the options the store was provisioned with.
type remoteStore struct {
	db   *sql.DB
	name string
}

// Create allocates an empty object; createOptions has already refused any
// per-object option, so opts is empty.
func (s remoteStore) Create(ctx context.Context, _ ...blobstore.CreateOption) (int64, error) {
	var id int64
	err := withBlob(ctx, s.db, func(bc blobConn) error {
		var e error
		id, e = bc.BlobCreate(ctx, s.name)
		return e
	})
	return id, err
}

func (s remoteStore) Delete(ctx context.Context, id int64) error {
	return withBlob(ctx, s.db, func(bc blobConn) error { return bc.BlobDelete(ctx, s.name, id) })
}

// createOptions refuses every per-call option: the server allocates with the
// store's provisioned options.
func (s remoteStore) createOptions(o objOptions) ([]blobstore.CreateOption, error) {
	if names := o.names(); len(names) > 0 {
		return nil, fmt.Errorf("%w: %s not supported by remote WriteFrom; set the default in the field's lob tag",
			sqlite.ErrUnsupportedBackend, strings.Join(names, ", "))
	}
	return nil, nil
}

// writeFrom streams r to the server as the object's content from offset 0, with
// no whole-object buffer.
func (s remoteStore) writeFrom(ctx context.Context, id int64, r io.Reader) (int64, error) {
	var n int64
	err := withBlob(ctx, s.db, func(bc blobConn) error {
		var e error
		n, e = bc.BlobWrite(ctx, s.name, id, r)
		return e
	})
	return n, err
}

func (s remoteStore) readAll(ctx context.Context, id int64) ([]byte, error) {
	var data []byte
	err := withBlob(ctx, s.db, func(bc blobConn) error {
		var e error
		data, e = bc.BlobRead(ctx, s.name, id)
		return e
	})
	return data, err
}

func (s remoteStore) size(ctx context.Context, id int64) (int64, error) {
	var sz int64
	err := withBlob(ctx, s.db, func(bc blobConn) error {
		var e error
		sz, e = bc.BlobSize(ctx, s.name, id)
		return e
	})
	return sz, err
}
