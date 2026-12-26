package orm

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

// CreateIfAbsent inserts v, as Create does, unless the table has a row with the same
// values in conflictColumns, and reports whether it did:
//
//	created, err := repo.CreateIfAbsent(ctx, &consent, "user_id", "client_id")
//
// The insert is one statement. Of several callers that insert the same row at the same
// time, one gets true. The others wait for the transaction that has inserted the row to
// end, and then get false, or insert their own when it was rolled back.
//
// Callers that wait for each other can end in a deadlock, on SQL Server also when they
// insert different rows. On a *liteorm.DB the insert that the database gave up for it runs
// again, a few times; the hooks don't. In a transaction the error is liteorm.ErrDeadlock,
// since the database has undone what came before in it: see [liteorm.TransactionRetry].
//
// conflictColumns are the columns of the primary key or of a unique index. A row that
// violates another unique constraint is a liteorm.ErrUnique, except on MySQL and MariaDB,
// whose statement can't name a constraint: there a conflict on any of them gives false.
// Without conflictColumns that is so on every backend but SQL Server, where it is an error.
//
// When the row is there, CreateIfAbsent reads and changes nothing. v keeps the key it
// has, and what the Before hooks and the time stamps set. The After hooks don't run. Read
// the row to have it; FirstOrCreate does both, in two statements, of which the second can
// fail with liteorm.ErrUnique. A soft-deleted row counts as there, unless conflictColumns
// are those of a unique index over the live rows only.
func (r *Repo[T]) CreateIfAbsent(ctx context.Context, v *T, conflictColumns ...string) (created bool, err error) {
	const verb = "CreateIfAbsent"
	if err := nilModel(verb, v); err != nil {
		return false, err
	}
	s, err := r.schema()
	if err != nil {
		return false, err
	}
	cols, err := r.createColumns(s)
	if err != nil {
		return false, err
	}
	u, err := r.upsert(verb, s, cols, query.OnConflict(conflictColumns...).DoNothing())
	if err != nil {
		return false, err
	}
	u.ifAbsent = true
	if err := r.checkRelations(verb, s, v); err != nil {
		return false, err
	}
	err = r.withSidecars(ctx, s, []*T{v}, false, func(r *Repo[T]) error {
		created, err = r.insert(ctx, verb, s, v, cols, u)
		return err
	})
	return created && err == nil, err
}

// deadlockAttempts is how often a statement runs that ends in a deadlock each time.
const deadlockAttempts = 8

// repeatOnDeadlock runs statement, and runs it again after a deadlock, in which the
// database has undone it. It does so only on a pool of connections. On a transaction, and on
// a pinned connection, which can be in one, more than the statement was undone.
func repeatOnDeadlock(ctx context.Context, sess liteorm.Session, statement func() error) error {
	attempts := 1
	if db, ok := sess.(*liteorm.DB); ok {
		if _, pool := db.Stats(); pool {
			attempts = deadlockAttempts
		}
	}
	for attempt := 1; ; attempt++ {
		err := statement()
		if !errors.Is(err, liteorm.ErrDeadlock) || attempt >= attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w; the last attempt failed: %w", ctx.Err(), err)
		case <-time.After(rand.N(time.Duration(attempt) * 10 * time.Millisecond)):
		}
	}
}
