package conformance_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type compoundLockRow struct{ ID, Grp int64 }

func (compoundLockRow) TableName() string { return "compound_lock_rows" }

// TestCompoundRowLockAllBackends: a row lock on a UNION holds the rows of every
// arm where the dialect takes one, and is refused before it reaches the server
// elsewhere; on a backend with row locks, locked subqueries as arms hold them
// too.
func TestCompoundRowLockAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS compound_lock_rows",
				"CREATE TABLE compound_lock_rows (id INTEGER NOT NULL PRIMARY KEY, grp INTEGER NOT NULL)",
				"INSERT INTO compound_lock_rows (id, grp) VALUES (1, 1), (2, 2), (3, 3)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS compound_lock_rows") })
			id := query.Col[int64]("id")
			row := func(sess liteorm.Session, n int64) *query.SelectBuilder[compoundLockRow] {
				return query.Select[compoundLockRow](sess).Filter(id.Eq(n))
			}
			feats := b.db.Dialect().Features()

			// holds ranges the locking query in a transaction and checks from
			// outside it which rows are locked.
			holds := func(name string, lock func(tx liteorm.Session) *query.SelectBuilder[compoundLockRow]) {
				t.Helper()
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if got, err := lock(tx).All(ctx); err != nil || len(got) != 2 {
					t.Fatalf("%s = %v, %v; want rows 1 and 2", name, got, err)
				}
				for n, want := range map[int64]bool{1: true, 2: true, 3: false} {
					other, err := b.db.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					_, err = row(other, n).ForUpdate().NoWait().All(ctx)
					if locked := errors.Is(err, liteorm.ErrLockTimeout); locked != want || err != nil && !locked {
						t.Errorf("%s: row %d locked = %v (%v), want %v", name, n, locked, err, want)
					}
					_ = other.Rollback(ctx)
				}
			}

			compound := func(sess liteorm.Session) *query.SelectBuilder[compoundLockRow] {
				return row(sess, 1).Union(row(sess, 2)).OrderBy(query.Asc(id)).ForUpdate()
			}
			if feats.Has(dialect.FeatCompoundRowLock) {
				holds("compound", compound)
			} else if _, err := compound(b.db).All(ctx); !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("compound: %v, want ErrUnsupported", err)
			}
			if feats.Has(dialect.FeatRowLocking) {
				holds("subquery arms", func(tx liteorm.Session) *query.SelectBuilder[compoundLockRow] {
					arm := func(alias string, n int64) *query.SelectBuilder[compoundLockRow] {
						return query.FromSubquery[compoundLockRow](tx, alias, row(tx, n).ForUpdate())
					}
					return arm("a", 1).Union(arm("b", 2))
				})
			}
		})
	}
}
