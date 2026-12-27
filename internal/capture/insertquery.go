package capture

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// InsertCounted runs ins, an INSERT of rows of the model t from ins.Query, or of given rows
// of which it leaves out those that conflict, and returns how many rows it stored. An insert
// that can conflict is tried again after a deadlock (see repeatOnDeadlock).
func InsertCounted(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, t reflect.Type) (n int64, err error) {
	err = RetryUpsert(ctx, sess, ins, func() error {
		n, err = insertCounted(ctx, sess, ins, t)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// RetryUpsert runs statement, which runs ins. When ins can conflict, it runs it again after a
// deadlock (see repeatOnDeadlock).
func RetryUpsert(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, statement func() error) error {
	if ins.OnConflict == nil {
		return statement()
	}
	return repeatOnDeadlock(ctx, sess, statement)
}

func insertCounted(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, t reflect.Type) (int64, error) {
	d := sess.Dialect()
	switch feat := d.Features(); {
	case feat.Has(dialect.FeatOutput):
		ins.Count = &sqlgen.RowCount{}
		q, args, err := ins.Build(d)
		if err != nil {
			return 0, err
		}
		n, err := readCount(ctx, sess, q, args)
		return n.V, err
	case ins.OnConflict != nil && feat.Has(dialect.FeatOnDuplicateKey):
		return countInserted(ctx, sess, ins, t)
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return 0, err
	}
	res, err := sess.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// countInserted is insertCounted on a dialect with ON DUPLICATE KEY UPDATE, whose affected
// rows don't tell a row that is stored from one that is left as it was. The statement counts
// on its connection (see sqlgen.RowCount).
func countInserted(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, t reflect.Type) (n int64, err error) {
	// A start of its own tells the count from one of another connection.
	count := sqlgen.RowCount{Column: markColumn(sess.Dialect(), t, ins), Start: int64(1)<<61 + rand.Int64N(1<<61)}
	ins.Count = &count
	q, args, err := ins.Build(sess.Dialect())
	if err != nil {
		return 0, err
	}
	run := func(sess liteorm.Session) error {
		if _, err := sess.Exec(ctx, count.CountReset()); err != nil {
			return err
		}
		if _, err := sess.Exec(ctx, q, args...); err != nil {
			return err
		}
		at, err := readCount(ctx, sess, sqlgen.CountQuery, nil)
		if err != nil {
			return fmt.Errorf("liteorm: the INSERT into %q ran, but counting the rows it stored failed: %w", ins.Table, err)
		}
		if n = at.V - count.Start + int64(len(ins.Rows)); !at.Valid || n < 0 || n > 1<<50 {
			return fmt.Errorf("liteorm: the INSERT into %q ran, but the connection doesn't tell how many rows it stored", ins.Table)
		}
		return nil
	}
	if db, ok := sess.(*liteorm.DB); ok {
		if err := db.RunPinned(ctx, func(pinned *liteorm.DB) error { return run(pinned) }); !errors.Is(err, liteorm.ErrNoConnPinning) {
			return n, err
		}
	}
	err = run(sess)
	return n, err
}

// readCount returns the number that the query q reads.
func readCount(ctx context.Context, sess liteorm.Session, q string, args []any) (n sql.Null[int64], err error) {
	rows, err := sess.Query(ctx, q, args...)
	if err != nil {
		return n, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return n, cmp.Or(rows.Err(), liteorm.ErrNoRows)
	}
	if err := rows.Scan(&n); err != nil {
		return n, err
	}
	for rows.Next() { // an error of what follows in a batch comes at the end
	}
	return n, rows.Err()
}
