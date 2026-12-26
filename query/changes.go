package query

import (
	"context"
	"reflect"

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
	out := []Change[T]{}
	if err := u.core.returningChanges(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// returningChanges is ReturningChanges into the slice of Changes that out points to.
func (u *updateCore) returningChanges(ctx context.Context, out any) error {
	scan.MustBeModel(u.model, reflect.TypeOf(out).Elem().Elem().Field(0).Type)
	d := u.sess.Dialect()
	if err := gateFeatures(dialect.FeatReturningOld, d); err != nil {
		return err
	}
	up, err := u.resolved()
	if err != nil {
		return err
	}
	up.Changes = true
	up.Returning = scan.ReadColumnsOf(u.model)
	up.ReturningTypes = outputTypes(d, u.model, up.Returning)
	q, args, err := up.Build(d)
	if err != nil {
		return err
	}
	rows, err := u.sess.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	return scan.PairsInto(rows, out, scan.ModeFor(u.sess, scan.CheckExact))
}
