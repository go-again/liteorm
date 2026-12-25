package sqlite

import (
	"database/sql"
	"errors"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlgen"
)

var errWrapTx = errors.New("sqlite: WrapTx takes a *liteorm.DB that this package opened, not a pinned one, and a transaction")

// WrapTx returns tx as a transaction of db, for LiteORM to work in a transaction that
// other code began on the same database, such as sqlc, a job queue or another ORM. Its
// statements are run, logged, observed and scanned as those of db are.
//
// Whoever began the transaction ends it. Commit and Rollback on the result do nothing but
// return an error that matches liteorm.ErrManagedTransaction. liteorm.Transaction on it
// runs its function in a savepoint: an error undoes that part, and the other code goes
// on. Once the transaction has ended, a statement on the result fails with an error that
// matches sql.ErrTxDone. A transaction is for one goroutine at a time, whichever side
// uses it.
//
// Begin tx on the pool that SQLDB(db) returns, so that its connection has the pragmas
// and settings of LiteORM's. On a database opened in-process it then takes the write lock
// when it begins, as LiteORM's own transactions do.
//
// It is an error when db is a database of another backend, or a pinned connection.
func WrapTx(db *liteorm.DB, tx *sql.Tx) (*liteorm.BoundTx, error) {
	if db == nil || tx == nil {
		return nil, errWrapTx
	}
	if _, ok := SQLDB(db); !ok {
		return nil, errWrapTx
	}
	bound, ok := sqladapter.WrapTx(db, tx)
	if !ok {
		return nil, errWrapTx
	}
	return bound, nil
}

// SQLTx returns the *sql.Tx behind sess, for other code to work in a transaction that
// LiteORM began, or in a savepoint of it. The second result is false for a *liteorm.DB
// and for a session of another backend.
//
// The transaction stays LiteORM's: code that is lent it must not commit it or roll it
// back. When it does, liteorm.Transaction returns an error that matches sql.ErrTxDone.
func SQLTx(sess liteorm.Session) (*sql.Tx, bool) {
	if sess.Dialect() != sqlgen.SQLite {
		return nil, false
	}
	return sqladapter.SQLTx(sess)
}
