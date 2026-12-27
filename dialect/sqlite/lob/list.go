package lob

import (
	"context"
	"iter"
	"time"

	"gosqlite.org/blobstore"
	"liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// Object is a stored large object as reported by the enumeration functions: its
// id, creation time, and logical (uncompressed) size in bytes. It is a listing
// record, not a handle — open the object with [OpenReader] / [OpenWriter] to access its
// bytes. CreatedAt is zero for objects written before the store tracked creation
// times.
type Object struct {
	ID        int64     // the id a row's orm.LOB field holds
	CreatedAt time.Time // when the object was created; zero if the store did not record it
	Size      int64     // logical (uncompressed) length in bytes
}

// enumStore resolves the blobstore backing T's LOB field on a local SQLite
// session opened by liteorm.org/dialect/sqlite; a remote (quicSQL) session
// yields sqlite.ErrUnsupportedSession, since blob enumeration is not exposed
// over the wire.
func enumStore[T any](sess liteorm.Session, field string) (*blobstore.Store, error) {
	b, err := bind[T](field)
	if err != nil {
		return nil, err
	}
	l, ok := localOf(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedSession
	}
	return l.storeForField(b)
}

func toObject(r blobstore.ObjectRecord) Object {
	return Object{ID: r.ID, CreatedAt: r.CreatedAt, Size: r.Size}
}

// List returns every live large object in the store backing T's LOB field, in
// ascending id order — the enumeration a storage browser needs (per-store size /
// age reporting, orphan sweeps). It reads the store directly and is independent
// of which rows reference which objects, so it also surfaces objects no row
// points at anymore.
//
// It materializes the whole set; for a store with a very large object count,
// stream with [Objects] or page with [ListAfter] instead.
func List[T any](ctx context.Context, sess liteorm.Session, field string) ([]Object, error) {
	st, err := enumStore[T](sess, field)
	if err != nil {
		return nil, err
	}
	recs, err := st.ListObjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Object, len(recs))
	for i, r := range recs {
		out[i] = toObject(r)
	}
	return out, nil
}

// ListAfter returns up to limit objects whose id is greater than afterID, in
// ascending id order — one keyset page. Pass afterID=0 for the first page and the
// last id of a page as the next call's afterID; a page shorter than limit is the
// last. A limit <= 0 means no bound. Keyset paging over the object id is a bounded
// range scan (no OFFSET cost), so it stays cheap on deep pages — the form a
// stateless (HTTP) storage browser should use.
func ListAfter[T any](ctx context.Context, sess liteorm.Session, field string, afterID int64, limit int) ([]Object, error) {
	st, err := enumStore[T](sess, field)
	if err != nil {
		return nil, err
	}
	recs, err := st.ListObjectsAfter(ctx, afterID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Object, len(recs))
	for i, r := range recs {
		out[i] = toObject(r)
	}
	return out, nil
}

// Objects streams the live large objects in T's store in ascending id order
// without materializing the whole set — the memory-safe enumeration for a store
// with a very large object count. A read error is delivered as the final pair
// (zero Object, non-nil error) and ends the sequence; break early to stop.
//
//	for o, err := range lob.Objects[Doc](ctx, db, "Content") {
//	    if err != nil { return err }
//	    // ... use o ...
//	}
func Objects[T any](ctx context.Context, sess liteorm.Session, field string) iter.Seq2[Object, error] {
	return func(yield func(Object, error) bool) {
		st, err := enumStore[T](sess, field)
		if err != nil {
			yield(Object{}, err)
			return
		}
		for rec, err := range st.Objects(ctx) {
			if err != nil {
				yield(Object{}, err)
				return
			}
			if !yield(toObject(rec), nil) {
				return
			}
		}
	}
}
