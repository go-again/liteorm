package orm_test

import (
	"context"
	"errors"
	"strings"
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
	leavesRow      bool // the statement that runs writes no row
}

func (d *deadlocking) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	if d.ran++; d.ran <= d.deadlocks {
		return nil, d.fails
	}
	if d.leavesRow {
		return noRow{}, nil
	}
	return oneRow{}, nil
}

type oneRow struct{}

func (oneRow) RowsAffected() int64 { return 1 }

type noRow struct{}

func (noRow) RowsAffected() int64 { return 0 }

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

func (deadlockingTx) Rollback(context.Context) error { return nil }

type cdLink struct {
	ID    int64 `orm:"id,pk,noauto"`
	N     int64 `orm:"n"`
	hooks int
}

func (l *cdLink) BeforeCreate(context.Context, *orm.Event[cdLink]) error { l.hooks++; return nil }

// TestInsertRepeats: CreateIfAbsent and Upsert, and InsertIfAbsent and Upsert of the query
// package, run their statement again after a deadlock, and nothing else, unless it is part of
// a transaction or runs on one connection. A Create and an upsert of several rows don't.
func TestInsertRepeats(t *testing.T) {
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
			for _, oc := range []query.OnConflictSpec{query.OnConflict("id").DoNothing(), query.OnConflict("id").DoUpdate("n")} {
				c.db.ran, v.hooks = 0, 0
				if err := orm.NewRepo[cdLink](sess).Upsert(ctx, &v, oc); !errors.Is(err, c.err) || c.db.ran != c.runs || v.hooks != 1 {
					t.Errorf("Upsert: %v after %d statements and %d hooks; want %v after %d and 1", err, c.db.ran, v.hooks, c.err, c.runs)
				}
				c.db.ran = 0
				if err := query.NewRepo[cdLink](sess).Upsert(ctx, &v, oc); !errors.Is(err, c.err) || c.db.ran != c.runs {
					t.Errorf("Upsert of query: %v after %d statements; want %v after %d", err, c.db.ran, c.err, c.runs)
				}
			}
			if c.on != "pool" {
				return
			}
			for name, write := range map[string]func() error{
				"Create": func() error { return orm.NewRepo[cdLink](sess).Create(ctx, &v) },
				"Insert": func() error { return query.NewRepo[cdLink](sess).Insert(ctx, &v) },
				"UpsertInBatches": func() error {
					return orm.NewRepo[cdLink](sess).UpsertInBatches(ctx, []*cdLink{&v}, query.OnConflict("id").DoUpdate("n"), 10)
				},
				"UpsertMany": func() error {
					return query.NewRepo[cdLink](sess).UpsertMany(ctx, []cdLink{v}, query.OnConflict("id").DoUpdate("n"))
				},
			} {
				if c.db.ran = 0; !errors.Is(write(), c.db.fails) || c.db.ran != 1 {
					t.Errorf("%s ran %d statements, want one that fails", name, c.db.ran)
				}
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

// TestUpsertFilterRepeats: an upsert with conditions runs again after a deadlock too, and
// then says whether the conditions left the row alone.
func TestUpsertFilterRepeats(t *testing.T) {
	ctx := t.Context()
	oc := query.OnConflict("id").DoUpdate("n").Filter(query.Col[int64]("n").Lt(5))
	for _, leaves := range []bool{false, true} {
		var want error
		if leaves {
			want = liteorm.ErrNoRows
		}
		db := deadlocking{deadlocks: 2, fails: liteorm.ErrDeadlock, leavesRow: leaves}
		pool := liteorm.New(deadlockingPool{&db}, sqlgen.SQLite)
		v := cdLink{ID: 1}
		if err := orm.NewRepo[cdLink](pool).Upsert(ctx, &v, oc); !errors.Is(err, want) || db.ran != 3 || v.hooks != 1 {
			t.Errorf("orm: %v after %d statements and %d hooks; want %v after 3 and 1", err, db.ran, v.hooks, want)
		}
		db.ran = 0
		if err := query.NewRepo[cdLink](pool).Upsert(ctx, &v, oc); !errors.Is(err, want) || db.ran != 3 {
			t.Errorf("query: %v after %d statements; want %v after 3", err, db.ran, want)
		}
	}
	db := deadlocking{}
	err := orm.NewRepo[cdLink](liteorm.New(&db, sqlgen.SQLite)).UpsertInBatches(ctx, []*cdLink{{ID: 1}}, oc, 0)
	if err == nil || !strings.Contains(err.Error(), "takes no Filter") || db.ran != 0 {
		t.Errorf("UpsertInBatches: %v after %d statements; want an error before any", err, db.ran)
	}
}
