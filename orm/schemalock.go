package orm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/pinned"
)

// schemaAttempts bounds how often applySchema tries again after losing a race
// with another session.
const schemaAttempts = 5

// applySchema brings s's tables up to the model and returns the plan it applied.
// Tables that already match are only read. Otherwise the catalog is read again
// and the statements run under the schema-change lock (see withSchemaLock), so
// concurrent instances make each change once.
//
// The lock can't cover everyone: a session that can't take one, or a program
// that creates the table itself. So a failure is retried when the catalog shows
// that the work left is no longer what the failed attempt planned, because
// another session did part of it, and when the failure is transient (a deadlock,
// a lock timeout) and the session is not a caller's transaction, which such a
// failure may have ended.
func applySchema(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) (schemaPlan, error) {
	return applyPlan(ctx, sess, func(sess liteorm.Session) (schemaPlan, error) { return planSchema(ctx, sess, s, cfg) })
}

// applyPlan is applySchema for the changes that plan reads from the catalog.
func applyPlan(ctx context.Context, sess liteorm.Session, planOn func(liteorm.Session) (schemaPlan, error)) (schemaPlan, error) {
	read := func() (schemaPlan, error) { return planOn(sess) }
	plan, err := unlocked(ctx, sess, read)
	if err != nil {
		return plan, err
	}
	_, onDB := sess.(*liteorm.DB)
	for attempt := 1; ; attempt++ {
		if len(plan.stmts) == 0 {
			return plan, plan.exec(ctx, sess)
		}
		var applied schemaPlan
		err := withSchemaLock(ctx, sess, func(sess liteorm.Session) (err error) {
			if applied, err = planOn(sess); err != nil {
				return err
			}
			return applied.exec(ctx, sess)
		})
		if err == nil {
			return applied, nil
		}
		if attempt == schemaAttempts {
			return applied, err
		}
		var perr error
		if plan, perr = unlocked(ctx, sess, read); perr != nil {
			return applied, err
		}
		if slices.Equal(plan.stmts, applied.stmts) && (!onDB || !liteorm.IsRetryable(err)) {
			return applied, err
		}
		select {
		case <-ctx.Done():
			return applied, err
		case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
		}
	}
}

// unlocked returns what read reads from the catalog without the schema-change lock. Another
// session that changes the schema can make it fail for the moment: SQL Server takes locks for
// such a read, and may choose it as the victim of a deadlock. It is tried again then, unless
// sess is a caller's transaction, which the failure may have ended.
func unlocked[P any](ctx context.Context, sess liteorm.Session, read func() (P, error)) (P, error) {
	_, onDB := sess.(*liteorm.DB)
	for attempt := 1; ; attempt++ {
		out, err := read()
		if err == nil || !onDB || attempt == schemaAttempts || !liteorm.IsRetryable(err) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
		}
	}
}

// withSchemaLock runs fn holding the lock that serializes schema changes across
// sessions. On a dialect with transactional DDL, fn runs in a transaction (a
// savepoint inside a caller's transaction) that takes the lock with its first
// statement, so its changes are all or nothing. Otherwise fn runs on one
// connection that holds the lock while it runs. fn runs on sess as it is when
// sess can't do that, or the dialect has no lock.
func withSchemaLock(ctx context.Context, sess liteorm.Session, fn func(liteorm.Session) error) error {
	d := sess.Dialect()
	if d.Features().Has(dialect.FeatTransactionalDDL) {
		b, ok := sess.(interface {
			Begin(context.Context) (*liteorm.Tx, error)
		})
		if !ok {
			return fn(sess)
		}
		tx, err := b.Begin(ctx)
		if errors.Is(err, liteorm.ErrNoTransactions) {
			return fn(sess)
		}
		if err != nil {
			return err
		}
		done := false
		defer func() {
			if !done {
				_ = tx.Rollback(ctx)
			}
		}()
		if err := lockSchemaChanges(ctx, tx); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		done = true
		return tx.Commit(ctx)
	}
	l, ok := d.(dialect.SchemaChangeLocker)
	if !ok {
		return fn(sess)
	}
	switch x := sess.(type) {
	case *liteorm.DB:
		if _, ok := x.Querier().(liteorm.ConnPinner); ok {
			take := func(conn *liteorm.DB) (bool, error) { return true, lockSchemaChanges(ctx, conn) }
			return pinned.Holding(ctx, x, l.UnlockSchemaChangesSQL(), take, func(conn *liteorm.DB) error { return fn(conn) })
		}
	case *liteorm.Tx:
		take := func() error { return lockSchemaChanges(ctx, x) }
		return pinned.HoldingTx(ctx, x, l.UnlockSchemaChangesSQL(), take, func() error { return fn(x) })
	}
	return fn(sess)
}

// lockSchemaChanges takes the dialect's schema-change lock on sess, waiting for
// another session that holds it. A dialect with neither form of it has none.
func lockSchemaChanges(ctx context.Context, sess liteorm.Session) error {
	switch l := sess.Dialect().(type) {
	case dialect.DatabaseLocker:
		if _, err := sess.Exec(ctx, l.LockDatabaseSQL()); err != nil {
			return fmt.Errorf("orm: lock the database for schema changes: %w", err)
		}
	case dialect.SchemaChangeLocker:
		got, err := queryInt(ctx, sess, l.LockSchemaChangesSQL())
		if err != nil {
			return fmt.Errorf("orm: lock the database for schema changes: %w", err)
		}
		if got != 1 {
			return fmt.Errorf("orm: lock the database for schema changes: the server did not grant the lock")
		}
	}
	return nil
}

// queryInt runs a query that yields one row with one integer.
func queryInt(ctx context.Context, sess liteorm.Session, query string) (int64, error) {
	rows, err := sess.Query(ctx, query)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var n int64
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, liteorm.ErrNoRows
	}
	if err := rows.Scan(&n); err != nil {
		return 0, err
	}
	return n, rows.Err()
}
