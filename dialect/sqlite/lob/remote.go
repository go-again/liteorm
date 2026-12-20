package lob

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// This file gives the whole-object large-object operations a remote (quicSQL)
// path. A remote session has no local *gosqlite.DB, so the blobstore engine runs
// on the server; the client ships whole objects. The streaming handle API
// (Open/Read/Truncate, which return io.WriterAt/ReaderAt) stays local — over the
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

// compressName maps the backend-neutral orm.Compression to the wire token the
// server's blob/provision op understands ("" = none = server default).
func compressName(c orm.Compression) string {
	switch c {
	case orm.CompressionFastest:
		return "fastest"
	case orm.CompressionFast:
		return "fast"
	case orm.CompressionDefault:
		return "default"
	case orm.CompressionBetter:
		return "better"
	case orm.CompressionBest:
		return "best"
	default:
		return ""
	}
}

// remoteOf returns the *sql.DB of a remote (quicSQL) SQLite session. Sessions on
// other dialects are not remote SQLite even when database/sql backs them.
func remoteOf(sess liteorm.Session) (*sql.DB, bool) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false
	}
	return sqlite.RawDB(sess)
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
	if db, ok := remoteOf(sess); ok { // remote
		var data []byte
		err := withBlob(ctx, db, func(bc blobConn) error {
			d, e := bc.BlobRead(ctx, b.store, id)
			data = d
			return e
		})
		return data, err
	}
	l, ok := localOf(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedBackend
	}
	st, err := l.storeForField(b)
	if err != nil {
		return nil, err
	}
	size, err := st.Size(ctx, id)
	if err != nil {
		return nil, err
	}
	rd, err := st.Reader(ctx, id)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, size)
	n, err := rd.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf[:n], nil
}

// writeFromRemote streams r as the whole content of the row's field over the
// wire: it allocates a server-side object on first use, persists its id back into
// the row (via SQL through sess), then streams the bytes (no whole-object buffer)
// and returns the number written.
func writeFromRemote[T any](ctx context.Context, sess liteorm.Session, db *sql.DB, row *T, b binding, r io.Reader) (int64, error) {
	rv := reflect.ValueOf(row).Elem()
	fv := rv.FieldByIndex(b.lf.Index)
	id := fv.Int()
	newlyAllocated := id == 0
	if newlyAllocated {
		if err := withBlob(ctx, db, func(bc blobConn) error {
			nid, e := bc.BlobCreate(ctx, b.store)
			id = nid
			return e
		}); err != nil {
			return 0, err
		}
		if err := setLOBID[T](ctx, sess, rv, b, id); err != nil {
			_ = withBlob(ctx, db, func(bc blobConn) error { return bc.BlobDelete(ctx, b.store, id) })
			return 0, fmt.Errorf("lob: persist object id: %w", err)
		}
		fv.SetInt(id)
	}
	var n int64
	if err := withBlob(ctx, db, func(bc blobConn) error {
		var e error
		n, e = bc.BlobWrite(ctx, b.store, id, r)
		return e
	}); err != nil {
		// A write failure on a just-allocated object would leave the row pointing at
		// an empty object; undo the allocation + id-writeback so first-write stays
		// all-or-nothing (matching the local WriteFrom's single-transaction write).
		if newlyAllocated {
			_ = withBlob(ctx, db, func(bc blobConn) error { return bc.BlobDelete(ctx, b.store, id) })
			_ = setLOBID[T](ctx, sess, rv, b, 0) // best-effort clear of the persisted id
			fv.SetInt(0)                         // reset in-memory regardless: the object is gone
		}
		return 0, err
	}
	return n, nil
}

// sizeRemote reports the byte length of the row's object over the wire.
func sizeRemote(ctx context.Context, db *sql.DB, store string, id int64) (int64, error) {
	var sz int64
	err := withBlob(ctx, db, func(bc blobConn) error {
		s, e := bc.BlobSize(ctx, store, id)
		sz = s
		return e
	})
	return sz, err
}

// dropRemote frees the row's object over the wire and clears the id column.
func dropRemote[T any](ctx context.Context, sess liteorm.Session, db *sql.DB, row *T, b binding) error {
	rv := reflect.ValueOf(row).Elem()
	fv := rv.FieldByIndex(b.lf.Index)
	id := fv.Int()
	if id == 0 {
		return nil
	}
	if err := withBlob(ctx, db, func(bc blobConn) error { return bc.BlobDelete(ctx, b.store, id) }); err != nil {
		return err
	}
	if err := setLOBID[T](ctx, sess, rv, b, 0); err != nil {
		return fmt.Errorf("lob: clear object id: %w", err)
	}
	fv.SetInt(0)
	return nil
}

// setLOBID persists id (or 0 to clear) into the row's LOB id column via SQL — the
// shared id write-back for the remote allocate/drop paths. Callers mirror the value
// into the in-memory field on success.
func setLOBID[T any](ctx context.Context, sess liteorm.Session, rv reflect.Value, b binding, id int64) error {
	pkv := rv.FieldByIndex(b.pkIndex).Interface()
	pkRef := string(sess.Dialect().QuoteIdent(nil, b.pkCol))
	_, err := query.Update[T](sess).Set(b.lf.Column, id).Where(pkRef+" = ?", pkv).Exec(ctx)
	return err
}
