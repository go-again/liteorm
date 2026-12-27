package lob

import (
	"context"
	"reflect"

	"gosqlite.org/blobstore"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// ObjectOption configures the content object an OpenWriter, Truncate or WriteFrom
// allocates: its at-rest compression level, overriding the model's
// lob:"compress=…" tag default for that one object (raw and compressed objects
// coexist in the same store), and its version-retention policy.
type ObjectOption func(*objOptions)

type objOptions struct {
	compression    orm.Compression
	hasCompression bool
	retention      *RetentionPolicy
}

// WithCompression sets the compression level for the content object allocated by
// this OpenWriter/Truncate call, overriding the field's tag default. It applies only
// when the object is first created; on an already-allocated field it is ignored
// (use SetCompression to change an existing object's level).
func WithCompression(c orm.Compression) ObjectOption {
	return func(o *objOptions) { o.compression, o.hasCompression = c, true }
}

// WithRetention sets the version-retention policy for the content object
// allocated by this OpenWriter/Truncate call (see NewVersion). Applies only on first
// creation; change an existing object's policy with SetRetention.
func WithRetention(p RetentionPolicy) ObjectOption {
	return func(o *objOptions) { o.retention = &p }
}

func collect(opts []ObjectOption) objOptions {
	var o objOptions
	for _, fn := range opts {
		fn(&o)
	}
	return o
}

// names lists the options that were set, by their constructor names.
func (o objOptions) names() []string {
	var out []string
	if o.hasCompression {
		out = append(out, "WithCompression")
	}
	if o.retention != nil {
		out = append(out, "WithRetention")
	}
	return out
}

func (o objOptions) createOpts() []blobstore.CreateOption {
	var out []blobstore.CreateOption
	if o.hasCompression {
		out = append(out, blobstore.WithObjectCompression(toBlobstoreCompression(o.compression)))
	}
	if o.retention != nil {
		out = append(out, blobstore.WithObjectVersioning(toBlobstorePolicy(*o.retention)))
	}
	return out
}

// SetCompression changes the at-rest compression level of the row's existing
// content object. A level-only change on an already-compressed object rewrites
// nothing (reads are level-agnostic); switching between raw and compressed
// rewrites the object's chunks in one transaction, content preserved. The field
// must be allocated (write something first) — ErrNotAllocated otherwise.
func SetCompression[T any](ctx context.Context, sess liteorm.Session, row *T, field string, c orm.Compression) error {
	l, ok := localOf(sess)
	if !ok {
		return sqlite.ErrUnsupportedSession
	}
	b, err := bind[T](field)
	if err != nil {
		return err
	}
	id := reflect.ValueOf(row).Elem().FieldByIndex(b.lf.GoIndex).Int()
	if id == 0 {
		return ErrNotAllocated
	}
	st, err := l.storeForField(b)
	if err != nil {
		return err
	}
	return st.SetCompression(ctx, id, toBlobstoreCompression(c))
}
