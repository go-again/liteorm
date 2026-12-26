package liteorm

// WithNullAsZero makes a read into a struct set a field that can't hold a NULL to
// its zero value when the column is NULL: 0, "", false, the zero time.Time. The
// default is false, and such a NULL is an error, so that "unknown" is never mistaken
// for a value.
//
// It is for a database whose columns gained NULLs without the program meaning
// anything by them, such as those a schema tool added to a table that had rows, and
// whose code expects the zero value there. A program that tells the two apart uses a
// field that holds NULL, such as a pointer or a sql.Null type; those read as they do
// without the option, and so does a field whose type implements sql.Scanner.
//
// The field is set, not left alone, for a plain type, a named one, a time with a
// tz: option and a field with a codec. The NULL itself is lost: an Update of the
// whole struct then writes the zero value to the row. query's ToNull assignment, which
// the setting allows for such a field, writes a NULL.
//
// Loading a relation takes a zero key for the NULL it was read from, and looks up
// nothing for it, unless the key's column is a primary key or declared not null.
//
// It covers the reads that WithStrictScan covers. A read of a single column (Pluck,
// Raw of a scalar, an aggregate) has no field, and a NULL its type can't hold stays
// an error there.
//
// Transactions started from the DB and handles pinned to one of its connections
// carry the setting. The front-ends find it through the session's NullAsZero
// method, so a Session of your own that wraps a DB has to pass that method on.
func WithNullAsZero(v bool) Option { return func(db *DB) { db.nullAsZero = v } }

// NullAsZero reports whether a NULL is read into a field that can't hold one as its
// zero value: the WithNullAsZero setting.
func (db *DB) NullAsZero() bool { return db.nullAsZero }

// NullAsZero reports the WithNullAsZero setting of the DB the transaction was
// started from.
func (t *BoundTx) NullAsZero() bool { return t.nullAsZero }
