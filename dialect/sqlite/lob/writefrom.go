package lob

import (
	"context"
	"io"
	"reflect"

	liteorm "liteorm.org"
)

// WriteFrom streams r into the row's content starting at offset 0, allocating the
// backing object (and writing its id back into the row) on first use, and returns
// the number of bytes written. It writes in one engine transaction. It does not
// truncate first, so writing fewer bytes than the object already holds leaves the
// trailing bytes — Truncate to the written length if you need an exact replace. A
// WithCompression / WithVersioning option configures the object on first creation.
// A first write that fails frees the object it allocated and leaves the field
// unallocated, on the row and the struct; a failed later write keeps the object.
//
// Over a remote (quicSQL) session, objects take the options the field's store
// was provisioned with (its lob tag); per-call options cannot be applied there,
// so passing any returns an error wrapping [sqlite.ErrUnsupportedBackend] that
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
	fv := rv.FieldByIndex(b.lf.Index)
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
			_ = st.Delete(ctx, id)
			_ = persistID[T](ctx, sess, rv, b, 0) // best-effort clear of the persisted id
			fv.SetInt(0)                          // reset in memory regardless: the object is gone
		}
		return 0, err
	}
	return n, nil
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
	tx.track(rv.FieldByIndex(b.lf.Index))
	id, err := ensure[T](ctx, tx.sess, cs, rv, b, collect(opts).createOpts()...)
	if err != nil {
		return 0, err
	}
	return cs.WriteAtFrom(ctx, id, 0, r)
}
