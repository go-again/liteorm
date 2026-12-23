package liteorm

// WithStrictScan makes every read of rows into a struct check the result's
// columns against the struct's fields. With v true the read is an error, whether
// or not the result has rows, when
//
//   - a result column maps to no readable field, which would discard its value;
//   - a readable field has no result column, which would leave it at its zero
//     value.
//
// The default is false: both pass without an error. The error names the columns
// and the fields.
//
// It covers every whole-row read of the query and orm packages: query.Raw into a
// struct, query.Into, the Select terminals, Returning, the orm reads and eager
// loads. A Select whose list is replaced with Project may leave fields out on
// purpose, so there only the first rule holds. A read of a single column (Pluck,
// Raw of a scalar, an aggregate) and the generated key an insert reads back have
// no fields to match.
//
// Transactions started from the DB and handles pinned to one of its connections
// carry the setting. The front-ends find it through the session's StrictScan
// method, so a Session of your own that wraps a DB has to pass that method on.
func WithStrictScan(v bool) Option { return func(db *DB) { db.strictScan = v } }

// StrictScan reports whether reads into a struct check the result's columns
// against its fields: the WithStrictScan setting.
func (db *DB) StrictScan() bool { return db.strictScan }

// StrictScan reports the WithStrictScan setting of the DB the transaction was
// started from.
func (t *BoundTx) StrictScan() bool { return t.strictScan }
