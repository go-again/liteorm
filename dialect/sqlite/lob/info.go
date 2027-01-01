package lob

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// Info is a backend-neutral summary of a large object's storage, returned by Stat.
type Info struct {
	Size        int64           // logical (uncompressed) length in bytes
	StoredBytes int64           // bytes the object's blocks occupy on disk (Unique+Shared)
	UniqueBytes int64           // bytes in blocks referenced only by this object
	SharedBytes int64           // bytes in blocks shared with clones/versions of it
	Ratio       float64         // StoredBytes/Size (0 when empty; <1 means compressed or sparse)
	ChunkSize   int64           // the object's chunk size
	Compressed  bool            // whether the object is stored compressed
	Level       orm.Compression // the level set on this object by WithCompression or SetCompression, for its later writes; CompressionNone if none was, whatever the field's tag says
}

// Stat reports the storage profile of the row's content object — logical size,
// bytes on disk, compression ratio/level, and the unique/shared split that makes
// a clone's cheapness visible. A field that was never written returns
// ErrNotAllocated.
func Stat[T any](ctx context.Context, sess liteorm.Session, row *T, field string) (Info, error) {
	l, ok := localOf(sess)
	if !ok {
		return Info{}, sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return Info{}, err
	}
	id := reflect.ValueOf(row).Elem().FieldByIndex(b.lf.GoIndex).Int()
	if id == 0 {
		return Info{}, ErrNotAllocated
	}
	st, err := l.storeForField(b)
	if err != nil {
		return Info{}, err
	}
	oi, err := st.Stat(ctx, id)
	if err != nil {
		return Info{}, err
	}
	return Info{
		Size: oi.Size, StoredBytes: oi.StoredBytes, UniqueBytes: oi.UniqueBytes,
		SharedBytes: oi.SharedBytes, Ratio: oi.Ratio, ChunkSize: oi.ChunkSize,
		Compressed: oi.Compressed, Level: fromBlobstoreCompression(oi.Level),
	}, nil
}

// Clone makes dst's content a copy-on-write copy of src's content object (the
// same field on both rows of the same model). It is O(metadata): no bytes are
// copied and the two objects share blocks until one is written, then diverge
// block-by-block. src must be allocated; dst's previous content, if any, is freed
// and replaced by the clone's id (persisted to dst's row and struct).
func Clone[T any](ctx context.Context, sess liteorm.Session, dst, src *T, field string) error {
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return err
	}
	srcID := reflect.ValueOf(src).Elem().FieldByIndex(b.lf.GoIndex).Int()
	if srcID == 0 {
		return ErrNotAllocated
	}
	st, err := l.storeForField(b)
	if err != nil {
		return err
	}
	newID, err := st.Clone(ctx, srcID)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(dst).Elem()
	fv := rv.FieldByIndex(b.lf.GoIndex)
	if err := persistID[T](ctx, sess, rv, b, newID); err != nil {
		err = fmt.Errorf("lob: persist clone id: %w", err)
		if derr := detached(ctx, func(ctx context.Context) error { return st.Delete(ctx, newID) }); derr != nil {
			err = errors.Join(err, fmt.Errorf("lob: free object: %w", derr))
		}
		return err
	}
	// Only now, so that no failure leaves the row with the id of a freed object.
	old := fv.Int()
	fv.SetInt(newID)
	if old != 0 {
		// Best effort: the clone is there, and only the old content stays behind.
		_ = detached(ctx, func(ctx context.Context) error { return st.Delete(ctx, old) })
	}
	return nil
}
