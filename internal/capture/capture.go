// Package capture runs an INSERT and writes the generated primary keys back
// into the inserted values. Both front-ends insert through it, so a key is read
// back the same way whichever one wrote the row.
package capture

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Insert runs ins and writes the generated primary key back into v, using the
// best mechanism the dialect supports: RETURNING (Postgres/SQLite) or OUTPUT
// (SQL Server) read back via a query, else LastInsertId (MySQL/SQLite). An
// upsert that updates the conflicting row reads back that row's key. An insert
// skipped by a DO NOTHING conflict, or an upsert that leaves the row as it was,
// returns no key and leaves v's key unchanged.
func Insert[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, v *T) error {
	if v == nil {
		return fmt.Errorf("liteorm: insert: nil *%T", *new(T))
	}
	if err := scan.ModelError[T](sess.Dialect()); err != nil {
		return err
	}
	d := sess.Dialect()
	pk, hasPK := scan.AutoPrimaryKey[T]()
	if hasPK && returnsWrittenRows(d) {
		_, err := returning[T](ctx, sess, ins, pk, func(rows liteorm.Rows, i int) error {
			if i > 0 {
				return nil
			}
			return scan.Into(rows, v)
		})
		return err
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	res, err := sess.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if hasPK && d.Features().Has(dialect.FeatLastInsertID) {
		// A statement that wrote no row (an upsert that did nothing, or set a
		// row to its current values) reports no key, as 0: v's key is then left
		// as it was.
		if li, ok := res.(liteorm.LastInsertIder); ok {
			if id, err := li.LastInsertId(); err == nil && id != 0 {
				scan.SetPrimaryKey(v, id)
			}
		}
	}
	return nil
}

// InsertMany runs one multi-row INSERT (ins.Rows holds the batch, ins.Rows[i]
// encoding vs[i]) and, on a dialect with RETURNING/OUTPUT, writes each
// generated primary key back into its element of vs. Without RETURNING it
// inserts the batch without reading keys back (callers that need generated keys
// on such dialects insert per row).
//
// No backend guarantees the order of RETURNING/OUTPUT rows, so keys are not
// matched by arrival order. For an integer key the returned keys are sorted
// ascending and assigned in input order; this relies on the database assigning
// auto-increment keys in row order within one statement. The statement must
// return exactly one key per row (so it cannot carry a DO NOTHING conflict
// clause); any other count is an error, reported after the statement has run.
// A non-integer generated key can only be captured for a single-row batch, and
// a larger batch is rejected before anything runs.
//
// An INSERT with no columns writes one row of defaults, so a batch of them runs
// one Insert per row instead.
func InsertMany[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, vs []*T) error {
	if i := slices.Index(vs, nil); i >= 0 {
		return fmt.Errorf("liteorm: insert: element %d is a nil *%T", i, *new(T))
	}
	if err := scan.ModelError[T](sess.Dialect()); err != nil {
		return err
	}
	if len(ins.Columns) == 0 && len(vs) > 1 && len(ins.Rows) == len(vs) {
		for i, v := range vs {
			one := ins
			one.Rows = ins.Rows[i : i+1]
			if err := Insert(ctx, sess, one, v); err != nil {
				return err
			}
		}
		return nil
	}
	d := sess.Dialect()
	pk, hasPK := scan.AutoPrimaryKey[T]()
	if hasPK && returnsWrittenRows(d) {
		intKey := integerKey[T]()
		if !intKey && len(vs) > 1 {
			return fmt.Errorf("liteorm: cannot match %d generated %q keys of a non-integer type to the rows of one INSERT into %q; insert one row at a time", len(vs), pk, ins.Table)
		}
		var keys []int64
		n, err := returning[T](ctx, sess, ins, pk, func(rows liteorm.Rows, i int) error {
			switch {
			case intKey:
				var k int64
				if err := rows.Scan(&k); err != nil {
					return err
				}
				keys = append(keys, k)
			case i == 0:
				return scan.Into(rows, vs[0])
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n != len(vs) {
			return fmt.Errorf("liteorm: INSERT into %q returned %d generated keys for %d rows", ins.Table, n, len(vs))
		}
		slices.Sort(keys)
		for i, k := range keys {
			scan.SetPrimaryKey(vs[i], k)
		}
		return nil
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	_, err = sess.ExecContext(ctx, q, args...)
	return err
}

// returnsWrittenRows reports whether d can return the rows a write statement
// touched, through RETURNING or OUTPUT.
func returnsWrittenRows(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatReturning) || d.Features().Has(dialect.FeatOutput)
}

// returning runs ins as a query that returns T's generated key column pk,
// handing each returned row and its 0-based position to scanRow. It reports how
// many rows came back; a scanRow error stops the read and is returned.
func returning[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, pk string, scanRow func(rows liteorm.Rows, i int) error) (int, error) {
	d := sess.Dialect()
	setReturning[T](&ins, d, pk)
	q, args, err := ins.Build(d)
	if err != nil {
		return 0, err
	}
	rows, err := sess.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		if err := scanRow(rows, n); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// setReturning makes ins return the generated key column pk. On an OUTPUT
// dialect it also supplies the key's SQL type, derived from T's key field
// through the dialect's type mapping, for the table variable the OUTPUT rows go
// into.
func setReturning[T any](ins *sqlgen.Insert, d dialect.Dialect, pk string) {
	ins.Returning = []string{pk}
	ins.ReturningTypes = nil
	if d.Features().Has(dialect.FeatOutput) {
		ins.ReturningTypes = []string{d.ColumnType(&dialect.Field{Name: pk, GoType: scan.GoTypeName(keyType[T]())})}
	}
}

// keyType is the Go type of T's primary-key field.
func keyType[T any]() reflect.Type {
	v, _ := scan.PrimaryKeyValue(new(T))
	return reflect.TypeOf(v)
}

// integerKey reports whether T's primary key is an integer (or a pointer to
// one).
func integerKey[T any]() bool {
	t := keyType[T]()
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}
