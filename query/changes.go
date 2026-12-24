package query

import (
	"context"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
)

// Change is one row an UPDATE wrote, as it was before the statement and as it is
// after it.
type Change[T any] struct {
	Before, After T
}

// ReturningChanges runs the UPDATE and returns each changed row twice, as it was
// before and as it is after, for an audit log or a diff. Both come from the one
// statement, so no other transaction's write can fall between them. Each half
// holds the columns a SELECT of T reads, scanned as Returning scans them.
//
// It is one statement on SQL Server (OUTPUT DELETED, INSERTED) and on Postgres
// since version 18 (RETURNING OLD, NEW), the dialects with
// dialect.FeatReturningOld. On any other it returns an error matching
// liteorm.ErrUnsupported and runs nothing: there, read the rows with a locking
// Select and update them in one transaction.
func (u *UpdateBuilder[T]) ReturningChanges(ctx context.Context) ([]Change[T], error) {
	d := u.sess.Dialect()
	if err := gateFeatures(dialect.FeatReturningOld, d); err != nil {
		return nil, err
	}
	up, err := u.resolved()
	if err != nil {
		return nil, err
	}
	up.Changes = true
	up.Returning = scan.ReadColumns[T]()
	up.ReturningTypes = outputTypes[T](d, up.Returning)
	q, args, err := up.Build(d)
	if err != nil {
		return nil, err
	}
	rows, err := u.sess.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return scan.Pairs(rows, scan.CheckFor(u.sess, scan.CheckExact), func(before, after T) Change[T] {
		return Change[T]{Before: before, After: after}
	})
}
