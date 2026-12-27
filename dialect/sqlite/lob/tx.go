package lob

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"

	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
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
	// with its value before the first change, so a rollback can put it back.
	// tracked lists the fields in the order they were first changed.
	saved   map[*orm.LOB]savedID
	tracked []*orm.LOB
}

// savedID is an object-id field's value before the transaction changed it, and
// how to read the id its row holds.
type savedID struct {
	prev   orm.LOB
	stored func(context.Context, liteorm.Session) (int64, error)
}

// track records the current value of row rv's object-id field, unless it is
// already tracked, before an operation that may change it.
func track(tx *Tx, rv reflect.Value, b binding) {
	field := rv.FieldByIndex(b.lf.GoIndex).Addr().Interface().(*orm.LOB)
	if _, ok := tx.saved[field]; ok {
		return
	}
	if tx.saved == nil {
		tx.saved = map[*orm.LOB]savedID{}
	}
	tx.saved[field] = savedID{prev: *field, stored: func(ctx context.Context, sess liteorm.Session) (int64, error) {
		return storedID(ctx, sess, rv, b)
	}}
	tx.tracked = append(tx.tracked, field)
}

// restore puts every tracked field back to its value before the transaction.
func (tx *Tx) restore() {
	for field, s := range tx.saved {
		*field = s.prev
	}
}

// notCommitted reports whether the rows, read through sess after the
// transaction ended, show that it did not commit: a field the transaction
// changed is not what its row holds. One field settles it, since the
// transaction is atomic. It is false when the rows can't be read.
func (tx *Tx) notCommitted(ctx context.Context, sess liteorm.Session) bool {
	for _, field := range tx.tracked {
		s := tx.saved[field]
		if *field == s.prev {
			continue
		}
		var id int64
		err := detached(ctx, func(ctx context.Context) (err error) {
			id, err = s.stored(ctx, sess)
			return err
		})
		return err == nil && id != field.ID()
	}
	return false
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
// When COMMIT itself fails, InTx returns its error and rolls back. If there is
// nothing left to roll back, the transaction has ended one way or the other, so
// InTx reads a changed row back to tell which: it restores the object ids if the
// commit did not take effect and leaves them if it did, or if the row can't be
// read. After an error from COMMIT, re-read the rows before retrying.
//
// The rollback runs even when ctx is canceled, so the pinned connection returns
// to the pool without an open transaction; if the rollback itself fails, the
// connection is discarded rather than reused.
//
// Run AutoMigrate before the first InTx (so the content store is already
// provisioned) and keep the pool at more than one connection (the default), since
// the transaction holds one connection for its duration.
func InTx(ctx context.Context, sess liteorm.Session, fn func(tx *Tx) error) error {
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedSession
	}
	bound, sc, release, err := sqlite.PinConn(ctx, sess)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	if _, err := sc.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committing, committed := false, false
	tx := &Tx{sess: bound, l: l, sc: sc}
	defer func() {
		if committed {
			return
		}
		// Without a transaction to roll back after a COMMIT, the commit may have
		// taken effect. The connection is discarded by then, so the rows are read
		// through the pool, which has room for it.
		if rollbackOrDiscard(ctx, sc) || !committing || tx.notCommitted(ctx, sess) {
			tx.restore()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	committing = true
	if _, err := sc.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// rollbackOrDiscard rolls back the transaction open on sc and reports whether it
// did. The rollback must run even when ctx is already canceled (often the very
// reason the transaction failed), so it is detached from ctx's cancellation. If
// the rollback still fails, the connection is discarded instead of returning to
// the pool with the transaction open: a Raw callback returning driver.ErrBadConn
// makes database/sql close it.
func rollbackOrDiscard(ctx context.Context, sc *sql.Conn) bool {
	err := detached(ctx, func(ctx context.Context) error {
		_, err := sc.ExecContext(ctx, "ROLLBACK")
		return err
	})
	if err != nil {
		_ = sc.Raw(func(any) error { return driver.ErrBadConn })
	}
	return err == nil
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
	track(tx, rv, b)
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
	fv := rv.FieldByIndex(b.lf.GoIndex)
	id := fv.Int()
	if id == 0 {
		return nil
	}
	st, err := tx.l.storeForField(b)
	if err != nil {
		return err
	}
	cs := st.OnConn(tx.sc)
	track(tx, rv, b)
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
