package liteorm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// txConn records how its transactions begin and end: "begin", "save", then
// "commit" or "rollback" of the transaction and "release" or "undo" of a savepoint.
type txConn struct {
	recConn
	log  []string
	opts []TxOptions
	undo error // the error of rolling back to a savepoint
}

func (c *txConn) Begin(ctx context.Context) (Tx, error) { return c.BeginTx(ctx, TxOptions{}) }

func (c *txConn) BeginTx(_ context.Context, opts TxOptions) (Tx, error) {
	c.log, c.opts = append(c.log, "begin"), append(c.opts, opts)
	return logTx{recTx: recTx{&c.recConn}, c: c}, nil
}

type logTx struct {
	recTx
	c     *txConn
	depth int
}

func (t logTx) Begin(context.Context) (Tx, error) {
	t.c.log = append(t.c.log, "save")
	t.depth++
	return t, nil
}

func (t logTx) Commit(ctx context.Context) error {
	if t.depth == 0 {
		t.c.log = append(t.c.log, "commit")
		return nil
	}
	t.c.log = append(t.c.log, "release")
	return ctx.Err()
}

func (t logTx) Rollback(ctx context.Context) error {
	if t.depth == 0 {
		t.c.log = append(t.c.log, "rollback")
		return nil
	}
	t.c.log = append(t.c.log, "undo")
	return errors.Join(ctx.Err(), t.c.undo)
}

// TestTransactionOptions: the four forms begin their transaction, and each attempt
// of a retry, with the options they are given.
func TestTransactionOptions(t *testing.T) {
	ctx := context.Background()
	opts := TxOptions{IsoLevel: IsoSerializable, ReadOnly: true}
	ok := func(*BoundTx) error { return nil }
	value := func(*BoundTx) (int, error) { return 7, nil }
	for name, run := range map[string]func(db *DB, opts ...TxOptions) error{
		"Transaction":      func(db *DB, o ...TxOptions) error { return Transaction(ctx, db, ok, o...) },
		"TransactionValue": func(db *DB, o ...TxOptions) error { _, err := TransactionValue(ctx, db, value, o...); return err },
		"TransactionRetry": func(db *DB, o ...TxOptions) error { return TransactionRetry(ctx, db, RetryPolicy{}, ok, o...) },
		"TransactionRetryValue": func(db *DB, o ...TxOptions) error {
			_, err := TransactionRetryValue(ctx, db, RetryPolicy{}, value, o...)
			return err
		},
	} {
		c := &txConn{}
		db := New(c, sqlgen.SQLite)
		if err := errors.Join(run(db, opts), run(db)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !slices.Equal(c.opts, []TxOptions{opts, {}}) {
			t.Errorf("%s began with %+v", name, c.opts)
		}
		if err := run(db, opts, opts); err == nil || len(c.opts) != 2 {
			t.Errorf("%s with two options: %v, began %d", name, err, len(c.opts))
		}
	}

	c := &txConn{}
	n := 0
	if err := TransactionRetry(ctx, New(c, sqlgen.SQLite), RetryPolicy{Max: 3}, func(*BoundTx) error {
		if n++; n < 3 {
			return ErrSerialization
		}
		return nil
	}, opts); err != nil || !slices.Equal(c.opts, []TxOptions{opts, opts, opts}) {
		t.Errorf("three attempts: %v, began with %+v", err, c.opts)
	}
}

// TestTransactionNested: on a transaction the forms run their function in a
// savepoint, once, and take no options.
func TestTransactionNested(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	nest := func(inner func(tx *BoundTx) error) (*txConn, error) {
		c := &txConn{}
		var err error
		if outer := Transaction(ctx, New(c, sqlgen.SQLite), func(tx *BoundTx) error { err = inner(tx); return nil }); outer != nil {
			t.Fatal(outer)
		}
		return c, err
	}
	calls := 0
	for name, tc := range map[string]struct {
		inner func(tx *BoundTx) error
		want  error
		log   string
	}{
		"commits":      {func(tx *BoundTx) error { return Transaction(ctx, tx, func(*BoundTx) error { return nil }) }, nil, "begin save release commit"},
		"rolls back":   {func(tx *BoundTx) error { return Transaction(ctx, tx, func(*BoundTx) error { return boom }) }, boom, "begin save undo commit"},
		"zero options": {func(tx *BoundTx) error { return Transaction(ctx, tx, func(*BoundTx) error { return nil }, TxOptions{}) }, nil, "begin save release commit"},
		"options": {func(tx *BoundTx) error {
			return Transaction(ctx, tx, func(*BoundTx) error { return nil }, TxOptions{ReadOnly: true})
		}, ErrUnsupported, "begin commit"},
		"BeginTx": {func(tx *BoundTx) error { _, err := tx.BeginTx(ctx, TxOptions{IsoLevel: IsoSerializable}); return err }, ErrUnsupported, "begin commit"},
		"ended by fn": {func(tx *BoundTx) error {
			return Transaction(ctx, tx, func(sp *BoundTx) error { _ = sp.Commit(ctx); return nil })
		}, ErrManagedTransaction, "begin save undo commit"},
		"is tried once": {func(tx *BoundTx) error {
			return TransactionRetry(ctx, tx, RetryPolicy{Max: 5}, func(*BoundTx) error { calls++; return ErrDeadlock })
		}, ErrDeadlock, "begin save undo commit"},
	} {
		c, err := nest(tc.inner)
		if !errors.Is(err, tc.want) || strings.Join(c.log, " ") != tc.log {
			t.Errorf("%s: %v, %v; want %v, %s", name, err, c.log, tc.want, tc.log)
		}
	}
	if calls != 1 {
		t.Errorf("a nested retry ran %d times", calls)
	}
}

// TestTransactionNestedContext: a savepoint whose context ended is rolled back all
// the same, and a rollback that fails is reported, since the enclosing transaction
// may go on to commit.
func TestTransactionNestedContext(t *testing.T) {
	ctx := context.Background()
	c := &txConn{}
	tx, err := New(c, sqlgen.SQLite).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inner, cancel := context.WithCancel(ctx)
	if err := Transaction(inner, tx, func(*BoundTx) error { cancel(); return nil }); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "rolling back") {
		t.Errorf("a cancelled context: %v", err)
	}
	if got := strings.Join(c.log, " "); got != "begin save undo" {
		t.Errorf("ran %s", got)
	}

	c.undo = errors.New("no such savepoint")
	if err := Transaction(ctx, tx, func(*BoundTx) error { return ErrDeadlock }); !IsRetryable(err) || !errors.Is(err, c.undo) {
		t.Errorf("a failed rollback: %v", err)
	}
}
