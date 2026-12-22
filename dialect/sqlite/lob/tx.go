package lob

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TxWriter is an io.WriterAt+io.Closer over a large object's content written
// inside an InTx transaction. Close is a no-op — InTx owns the transaction.
type TxWriter interface {
	io.WriterAt
	io.Closer
}

// Tx is the handle passed to InTx's callback: a transaction on a single pinned
// connection that carries both the ORM session (Session) and the large-object
// content writes, so they commit or roll back together.
type Tx struct {
	sess *liteorm.DB
	l    local
	sc   *sql.Conn
	// saved holds each object-id field OpenWriterTx, WriteFromTx or DropTx may change,
	// with its value before the change, so a rollback can put it back.
	saved []savedID
}

// savedID is an object-id field and its value before the transaction changed it.
type savedID struct {
	fv   reflect.Value
	prev int64
}

// track records fv's current value before an operation that may change it.
func (tx *Tx) track(fv reflect.Value) {
	tx.saved = append(tx.saved, savedID{fv: fv, prev: fv.Int()})
}

// restore puts every tracked field back to its value before the transaction. It
// walks the records newest first, so a field changed twice ends at its earliest
// value.
func (tx *Tx) restore() {
	for i := len(tx.saved) - 1; i >= 0; i-- {
		tx.saved[i].fv.SetInt(tx.saved[i].prev)
	}
}

// Session returns the transaction-bound session for ORM / query work — e.g.
// orm.NewRepo(tx.Session()) or query.Select[T](tx.Session()). Its writes run on
// the same connection and transaction as the content written via OpenWriterTx / DropTx.
func (tx *Tx) Session() liteorm.Session { return tx.sess }

// InTx runs fn inside one transaction on a single pinned connection from sess's
// pool. The ORM work done via tx.Session() and the large-object content written
// via OpenWriterTx / DropTx all run on that connection, so a returned error (or panic)
// rolls back the row changes AND the content together, and a nil return commits
// both. This closes the gap that plain lob.OpenWriter content writes are not part of an
// ORM transaction.
//
// The transaction begins with BEGIN IMMEDIATE, taking the database's write lock
// up front, so a callback that reads and then writes waits its turn under
// busy_timeout when InTx begins instead of failing mid-transaction while another
// connection writes.
//
// A rollback also restores the object id of every row struct passed to OpenWriterTx,
// WriteFromTx or DropTx to its value before the transaction (zero for an object
// allocated inside it), so retrying with the same struct allocates afresh rather
// than addressing an object the rollback freed. Other fields the callback set,
// such as a primary key filled in by an insert, are not restored.
//
// The rollback runs even when ctx is cancelled, so the pinned connection returns
// to the pool without an open transaction; if the rollback itself fails, the
// connection is discarded rather than reused.
//
// Run AutoMigrate before the first InTx (so the content store is already
// provisioned) and keep the pool at more than one connection (the default), since
// the transaction holds one connection for its duration.
func InTx(ctx context.Context, sess liteorm.Session, fn func(tx *Tx) error) error {
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedBackend
	}
	bound, sc, release, err := sqlite.PinConn(ctx, sess)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	if _, err := sc.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	tx := &Tx{sess: bound, l: l, sc: sc}
	defer func() {
		if !committed {
			rollbackOrDiscard(ctx, sc)
			tx.restore()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if _, err := sc.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// rollbackTimeout bounds the rollback InTx issues after a failed transaction.
const rollbackTimeout = 5 * time.Second

// rollbackOrDiscard rolls back the transaction open on sc. The rollback must run
// even when ctx is already cancelled (often the very reason the transaction
// failed), so it uses a context detached from ctx's cancellation, bounded by
// rollbackTimeout. If the rollback still fails, the connection is discarded
// instead of returning to the pool with the transaction open: a Raw callback
// returning driver.ErrBadConn makes database/sql close it.
func rollbackOrDiscard(ctx context.Context, sc *sql.Conn) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	if _, err := sc.ExecContext(rctx, "ROLLBACK"); err != nil {
		_ = sc.Raw(func(any) error { return driver.ErrBadConn })
	}
}

// OpenWriterTx returns an io.WriterAt over the row's content, allocating the backing
// object (and writing its id back into the row) on first use — all inside the
// InTx transaction, so the content and the row id commit or roll back together.
// A WithCompression option sets the object's at-rest compression.
func OpenWriterTx[T any](ctx context.Context, tx *Tx, row *T, field string, opts ...ObjectOption) (TxWriter, error) {
	b, err := bind[T](field)
	if err != nil {
		return nil, err
	}
	st, err := tx.l.storeForField(b)
	if err != nil {
		return nil, err
	}
	cs := st.OnConn(tx.sc)
	rv := reflect.ValueOf(row).Elem()
	tx.track(rv.FieldByIndex(b.lf.Index))
	id, err := ensure[T](ctx, tx.sess, cs, rv, b, collect(opts).createOpts()...)
	if err != nil {
		return nil, err
	}
	return &connWriter{ctx: ctx, cs: cs, id: id}, nil
}

// DropTx frees the row's content object and clears the field inside the InTx
// transaction, so a row and its content can be deleted atomically. No-op for a
// field that was never written.
func DropTx[T any](ctx context.Context, tx *Tx, row *T, field string) error {
	b, err := bind[T](field)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(row).Elem()
	fv := rv.FieldByIndex(b.lf.Index)
	id := fv.Int()
	if id == 0 {
		return nil
	}
	st, err := tx.l.storeForField(b)
	if err != nil {
		return err
	}
	cs := st.OnConn(tx.sc)
	tx.track(fv)
	if err := cs.Delete(ctx, id); err != nil && !errors.Is(err, blobstore.ErrNotFound) {
		return err
	}
	if err := persistID[T](ctx, tx.sess, rv, b, 0); err != nil {
		return fmt.Errorf("lob: clear object id: %w", err)
	}
	fv.SetInt(0)
	return nil
}

// connWriter adapts a *blobstore.ConnStore to io.WriterAt for a single object.
type connWriter struct {
	ctx context.Context
	cs  *blobstore.ConnStore
	id  int64
}

func (w *connWriter) WriteAt(p []byte, off int64) (int, error) {
	return w.cs.WriteAt(w.ctx, w.id, p, off)
}
func (w *connWriter) Close() error { return nil }
