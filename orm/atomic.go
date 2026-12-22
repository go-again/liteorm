package orm

import (
	"context"

	liteorm "liteorm.org"
)

// atomically runs fn on sess. When the work takes several statements (multi)
// and sess is a *liteorm.DB, fn runs on a transaction instead, so a failure in
// any statement rolls back the ones before it. On any other session, such as a
// transaction, fn runs on that session as is, and the caller's transaction
// decides what a failure undoes.
func atomically(ctx context.Context, sess liteorm.Session, multi bool, fn func(liteorm.Session) error) error {
	db, ok := sess.(*liteorm.DB)
	if !ok || !multi {
		return fn(sess)
	}
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return fn(tx) })
}
