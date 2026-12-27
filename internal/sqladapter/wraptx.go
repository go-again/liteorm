package sqladapter

import (
	"database/sql"
	"runtime"
	"sync"
	"weak"

	liteorm "liteorm.org"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/savepoint"
)

// WrapTx returns tx, which other code began and will end, as a transaction of db. The
// result is false when db isn't on an adapter of this package.
func WrapTx(db *liteorm.DB, tx *sql.Tx) (*liteorm.Tx, bool) {
	b, ok := db.Querier().(interface {
		adapt(*sql.Tx) liteorm.BackendTx
	})
	if !ok {
		return nil, false
	}
	return db.WrapTx(b.adapt(tx)), true
}

func (b beginner) adapt(tx *sql.Tx) liteorm.BackendTx {
	t := newTxAdapter(tx, b.cfg)
	t.saves = sharedSaves(tx, t.saves)
	return t
}

// SQLTx returns the *sql.Tx behind sess, a transaction or a savepoint of this package's
// adapters, for other code to work in. The result is false for any other session.
func SQLTx(sess liteorm.Session) (*sql.Tx, bool) {
	b, ok := sess.(*liteorm.Tx)
	if !ok {
		return nil, false
	}
	t, ok := pinned.Unwrap(b.Querier()).(interface{ share() *sql.Tx })
	if !ok {
		return nil, false
	}
	return t.share(), true
}

func (q txQuerier) share() *sql.Tx {
	sharedSaves(q.tx, q.saves)
	return q.tx
}

// shared holds the savepoints of each transaction that other code has the *sql.Tx of, by
// a weak.Pointer[sql.Tx]. Such a transaction may get more adapters than one, when the
// code hands it back to LiteORM. They number their savepoints together, as those of one
// adapter are: a database keeps only the last of two savepoints with one name, or goes
// back to the wrong one.
var shared sync.Map

// sharedSaves returns the savepoints of tx, which are saves unless it has some already.
func sharedSaves(tx *sql.Tx, saves *savepoint.Stack) *savepoint.Stack {
	key := weak.Make(tx)
	got, known := shared.LoadOrStore(key, saves)
	if !known {
		runtime.AddCleanup(tx, func(key weak.Pointer[sql.Tx]) { shared.Delete(key) }, key)
	}
	return got.(*savepoint.Stack)
}
