package orm

import (
	"context"
	"reflect"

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
	return r.core.createIfAbsent(ctx, v, conflictColumns)
}

func (r *repoCore) createIfAbsent(ctx context.Context, v any, conflictColumns []string) (created bool, err error) {
	const verb = "CreateIfAbsent"
	rv, err := r.structOf(verb, v)
	if err != nil {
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
	if err := r.checkRelations(verb, s, rv); err != nil {
		return false, err
	}
	err = r.withSidecars(ctx, s, []reflect.Value{rv}, false, func(r *repoCore) error {
		created, err = r.insert(ctx, verb, s, rv, cols, u)
		return err
	})
	return created && err == nil, err
}

// CreateInBatchesIfAbsent inserts those of vs that the table has no row for with the same
// values in conflictColumns, as UpsertInBatches with DoNothing does, and returns how many it
// stored:
//
//	stored, err := repo.CreateInBatchesIfAbsent(ctx, heartbeats, 100, "hash")
//
// conflictColumns are as for CreateIfAbsent. A row that a trigger writes doesn't count.
//
// The hooks, the auto timestamps, the size of a batch and what a failure undoes are as with
// CreateInBatches, except that the After hooks run for the stored elements alone. A
// statement for many rows doesn't say which those are, so a model with an After hook, or with
// a hook-synced search sidecar (see SyncHooks), is inserted row by row, and gets the keys
// that the database assigns. Without either an element keeps the key it has.
//
// Of several elements with the same values in the conflict columns the first is stored, but on
// SQL Server they are an error unless the model is inserted row by row. After a deadlock a
// call that takes one statement runs again as CreateIfAbsent does; with several, or in a
// transaction, the error is liteorm.ErrDeadlock: see [liteorm.TransactionRetry].
func (r *Repo[T]) CreateInBatchesIfAbsent(ctx context.Context, vs []*T, batchSize int, conflictColumns ...string) (stored int64, err error) {
	oc := query.OnConflict(conflictColumns...).DoNothing()
	return r.core.insertInBatches(ctx, "CreateInBatchesIfAbsent", vs, &oc, true, batchSize)
}
