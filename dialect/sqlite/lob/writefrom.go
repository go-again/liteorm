package lob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
)

// WriteFrom streams r into the row's content starting at offset 0, allocating the
// backing object (and writing its id back into the row) on first use, and returns
// the number of bytes written. It writes in one engine transaction. It does not
// truncate first, so writing fewer bytes than the object already holds leaves the
// trailing bytes — Truncate to the written length if you need an exact replace. A
// WithCompression / WithRetention option configures the object on first creation.
// A first write that fails frees the object it allocated and leaves the field
// unallocated, on the row and the struct, even when it failed because ctx ended;
// a failed later write keeps the object. If that cleanup fails too, its error is
// joined to the write's and the field keeps the empty object, on the row and the
// struct, for the next write to use.
//
// Over a remote (quicSQL) session, objects take the options the field's store
// was provisioned with (its lob tag); per-call options cannot be applied there,
// so passing any returns an error wrapping [sqlite.ErrUnsupportedSession] that
// names the option, before anything is written.
func WriteFrom[T any](ctx context.Context, sess liteorm.Session, row *T, field string, r io.Reader, opts ...ObjectOption) (int64, error) {
	b, err := bind[T](field)
	if err != nil {
		return 0, err
	}
	st, err := resolveStore(sess, b)
	if err != nil {
		return 0, err
	}
	createOpts, err := st.createOptions(collect(opts))
	if err != nil {
		return 0, err
	}
	rv := reflect.ValueOf(row).Elem()
	fv := rv.FieldByIndex(b.lf.GoIndex)
	fresh := fv.Int() == 0
	id, err := ensure[T](ctx, sess, st, rv, b, createOpts...)
	if err != nil {
		return 0, err
	}
	n, err := st.writeFrom(ctx, id, r)
	if err != nil {
		// A failed first write would leave the row pointing at an empty object;
		// undo the allocation and the id write-back so a first write is
		// all-or-nothing. A failed later write keeps the object.
		if fresh {
			err = errors.Join(err, deallocate[T](ctx, sess, st, rv, b, id))
		}
		return 0, err
	}
	return n, nil
}

// deallocate takes object id from the row: it clears the id in the row, frees the object,
// which may be gone already, and clears the field. The id goes first, so no
// failure leaves the row naming a freed object, whose id another row's object
// may take. If the object can't be freed, the id is written back, so the row,
// the field and the store still agree; only when that fails as well does the
// object stay behind with no row naming it.
func deallocate[T any](ctx context.Context, sess liteorm.Session, c creator, rv reflect.Value, b binding, id int64) error {
	if err := detached(ctx, func(ctx context.Context) error { return persistID[T](ctx, sess, rv, b, 0) }); err != nil {
		return fmt.Errorf("lob: clear object id: %w", err)
	}
	fv := rv.FieldByIndex(b.lf.GoIndex)
	fv.SetInt(0)
	err := detached(ctx, func(ctx context.Context) error { return c.Delete(ctx, id) })
	if err == nil || errors.Is(err, blobstore.ErrNotFound) {
		return nil
	}
	err = fmt.Errorf("lob: free object: %w", err)
	if perr := detached(ctx, func(ctx context.Context) error { return persistID[T](ctx, sess, rv, b, id) }); perr != nil {
		return errors.Join(err, fmt.Errorf("lob: persist object id: %w", perr))
	}
	fv.SetInt(id)
	return err
}

// cleanupTimeout bounds each step that undoes a failed write or transaction.
const cleanupTimeout = 5 * time.Second

// detached runs a cleanup step under a context that keeps ctx's values but not
// its cancellation, which is often the very reason there is something to clean
// up, bounded by cleanupTimeout.
func detached(ctx context.Context, step func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	return step(ctx)
}

// WriteFromTx is WriteFrom inside an InTx transaction: the content stream and the
// row's id-writeback commit or roll back with the rest of the transaction.
func WriteFromTx[T any](ctx context.Context, tx *Tx, row *T, field string, r io.Reader, opts ...ObjectOption) (int64, error) {
	b, err := bind[T](field)
	if err != nil {
		return 0, err
	}
	st, err := tx.l.storeForField(b)
	if err != nil {
		return 0, err
	}
	cs := st.OnConn(tx.sc)
	rv := reflect.ValueOf(row).Elem()
	track(tx, rv, b)
	id, err := ensure[T](ctx, tx.sess, cs, rv, b, collect(opts).createOpts()...)
	if err != nil {
		return 0, err
	}
	return cs.WriteAtFrom(ctx, id, 0, r)
}
