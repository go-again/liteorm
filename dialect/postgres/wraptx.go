package postgres

import (
	"errors"

	"github.com/jackc/pgx/v5"
	liteorm "liteorm.org"
	"liteorm.org/internal/pinned"
)

var errWrapTx = errors.New("postgres: WrapTx takes a *liteorm.DB that this package opened, not a pinned one, and a transaction")

// WrapTx returns tx as a transaction of db, for LiteORM to work in a transaction that
// other code began on the same database, such as sqlc or a job queue. Its statements are
// run, logged, observed and scanned as those of db are.
//
// Whoever began the transaction ends it. Commit and Rollback on the result do nothing but
// return an error that matches liteorm.ErrManagedTransaction. liteorm.Transaction on it
// runs its function in a savepoint: an error undoes that part, and the other code goes
// on. Once the transaction has ended, a statement on the result fails with an error that
// matches sql.ErrTxDone. A transaction is for one goroutine at a time, whichever side
// uses it.
//
// Begin tx on the pool that Pool(db) returns, so that its connection has the types and
// settings of LiteORM's. A library on database/sql has no pgx.Tx: open its *sql.DB on
// that pool with stdlib.OpenDBFromPool, take a *sql.Conn from it, and begin the pgx.Tx on
// the *pgx.Conn that its Raw method gives.
//
// It is an error when db is a database of another backend, or a pinned connection.
func WrapTx(db *liteorm.DB, tx pgx.Tx) (*liteorm.BoundTx, error) {
	if db == nil || tx == nil {
		return nil, errWrapTx
	}
	if _, ok := Pool(db); !ok {
		return nil, errWrapTx
	}
	return db.WrapTx(newTxAdapter(tx, nil)), nil
}

// Tx returns the pgx.Tx behind sess, for other code to work in a transaction that LiteORM
// began, or in a savepoint of it. The second result is false for a *liteorm.DB and for a
// session of another backend.
//
// The transaction stays LiteORM's: code that is lent it must not commit it or roll it
// back. When it does, liteorm.Transaction returns an error that matches sql.ErrTxDone.
func Tx(sess liteorm.Session) (pgx.Tx, bool) {
	b, ok := sess.(*liteorm.BoundTx)
	if !ok {
		return nil, false
	}
	t, ok := pinned.Unwrap(b.Querier()).(*txAdapter)
	if !ok {
		return nil, false
	}
	return t.tx, true
}
