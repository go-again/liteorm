package lob

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// WriteFrom streams r into the row's content starting at offset 0, allocating the
// backing object (and writing its id back into the row) on first use, and returns
// the number of bytes written. It writes in one engine transaction. It does not
// truncate first, so writing fewer bytes than the object already holds leaves the
// trailing bytes — Truncate to the written length if you need an exact replace. A
// WithCompression / WithVersioning option configures the object on first creation.
//
// Over a remote (quicSQL) session, objects take the options the field's store
// was provisioned with (its lob tag); per-call options cannot be applied there,
// so passing any returns an error wrapping [sqlite.ErrUnsupportedBackend] that
// names the option, before anything is written.
func WriteFrom[T any](ctx context.Context, sess liteorm.Session, row *T, field string, r io.Reader, opts ...Option) (int64, error) {
	if db, ok := remoteOf(sess); ok { // remote quicSQL session
		if names := collect(opts).names(); len(names) > 0 {
			return 0, fmt.Errorf("%w: %s not supported by remote WriteFrom; set the default in the field's lob tag",
				sqlite.ErrUnsupportedBackend, strings.Join(names, ", "))
		}
		b, err := bind[T](field)
		if err != nil {
			return 0, err
		}
		return writeFromRemote[T](ctx, sess, db, row, b, r)
	}
	l, ok := localOf(sess)
	if !ok {
		return 0, sqlite.ErrUnsupportedBackend
	}
	b, err := bind[T](field)
	if err != nil {
		return 0, err
	}
	st, err := l.storeForField(b)
	if err != nil {
		return 0, err
	}
	id, err := ensure[T](ctx, sess, st, reflect.ValueOf(row).Elem(), b, collect(opts).createOpts()...)
	if err != nil {
		return 0, err
	}
	return st.WriteAtFrom(ctx, id, 0, r)
}

// WriteFromTx is WriteFrom inside an InTx transaction: the content stream and the
// row's id-writeback commit or roll back with the rest of the transaction.
func WriteFromTx[T any](ctx context.Context, tx *Tx, row *T, field string, r io.Reader, opts ...Option) (int64, error) {
	b, err := bind[T](field)
	if err != nil {
		return 0, err
	}
	st, err := tx.l.storeForField(b)
	if err != nil {
		return 0, err
	}
	cs := st.OnConn(tx.sc)
	id, err := ensure[T](ctx, tx.sess, cs, reflect.ValueOf(row).Elem(), b, collect(opts).createOpts()...)
	if err != nil {
		return 0, err
	}
	return cs.WriteAtFrom(ctx, id, 0, r)
}
