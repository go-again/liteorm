package orm_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// deadlocking is a database whose first statements end in a deadlock.
type deadlocking struct {
	liteorm.Querier
	deadlocks, ran int
	fails          error
}

func (d *deadlocking) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	if d.ran++; d.ran <= d.deadlocks {
		return nil, d.fails
	}
	return oneRow{}, nil
}

type oneRow struct{}

func (oneRow) RowsAffected() int64 { return 1 }

// deadlockingPool is deadlocking with a pool of connections.
type deadlockingPool struct{ *deadlocking }

func (deadlockingPool) Stats() liteorm.PoolStats { return liteorm.PoolStats{} }

func (p deadlockingPool) Begin(ctx context.Context) (liteorm.Tx, error) {
	return p.BeginTx(ctx, liteorm.TxOptions{})
}

func (p deadlockingPool) BeginTx(context.Context, liteorm.TxOptions) (liteorm.Tx, error) {
	return deadlockingTx{db: p.deadlocking}, nil
}

type deadlockingTx struct {
	liteorm.Tx
	db *deadlocking
}

func (tx deadlockingTx) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	return tx.db.ExecContext(ctx, query, args...)
}

type cdLink struct {
	ID    int64 `orm:"id,pk,noauto"`
	hooks int
}

func (l *cdLink) BeforeCreate(context.Context, *orm.Event[cdLink]) error { l.hooks++; return nil }

// TestCreateIfAbsentRepeats: CreateIfAbsent, and InsertIfAbsent of the query package, run
// their statement again after a deadlock, and nothing else, unless it is part of a
// transaction or runs on one connection.
func TestCreateIfAbsentRepeats(t *testing.T) {
	deadlock := errors.Join(errors.New("1205"), liteorm.ErrDeadlock)
	for name, c := range map[string]struct {
		db   deadlocking
		on   string // "pool", "pinned" or "tx"
		runs int
		err  error
	}{
		"deadlocks":       {deadlocking{deadlocks: 3, fails: deadlock}, "pool", 4, nil},
		"no end of them":  {deadlocking{deadlocks: 1000, fails: deadlock}, "pool", 8, liteorm.ErrDeadlock},
		"a lock timeout":  {deadlocking{deadlocks: 1, fails: liteorm.ErrLockTimeout}, "pool", 1, liteorm.ErrLockTimeout},
		"in transaction":  {deadlocking{deadlocks: 1, fails: deadlock}, "tx", 1, liteorm.ErrDeadlock},
		"on a connection": {deadlocking{deadlocks: 1, fails: deadlock}, "pinned", 1, liteorm.ErrDeadlock},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, v := t.Context(), cdLink{ID: 1}
			pool := liteorm.New(deadlockingPool{&c.db}, sqlgen.SQLite)
			var sess liteorm.Session = pool
			switch c.on {
			case "pinned":
				sess = liteorm.New(&c.db, sqlgen.SQLite)
			case "tx":
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				sess = tx
			}
			created, err := orm.NewRepo[cdLink](sess).CreateIfAbsent(ctx, &v, "id")
			if !errors.Is(err, c.err) || created != (c.err == nil) || c.db.ran != c.runs || v.hooks != 1 {
				t.Errorf("created %t, %v after %d statements and %d hooks; want %v after %d and 1", created, err, c.db.ran, v.hooks, c.err, c.runs)
			}
			c.db.ran = 0
			inserted, err := query.NewRepo[cdLink](sess).InsertIfAbsent(ctx, &v, "id")
			if !errors.Is(err, c.err) || inserted != (c.err == nil) || c.db.ran != c.runs {
				t.Errorf("InsertIfAbsent: %t, %v after %d statements; want %v after %d", inserted, err, c.db.ran, c.err, c.runs)
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		db := deadlocking{deadlocks: 1000, fails: deadlock}
		_, err := orm.NewRepo[cdLink](liteorm.New(deadlockingPool{&db}, sqlgen.SQLite)).CreateIfAbsent(ctx, &cdLink{ID: 1}, "id")
		if !errors.Is(err, context.Canceled) || !errors.Is(err, liteorm.ErrDeadlock) {
			t.Errorf("got %v, want an error with both", err)
		}
	})
}
