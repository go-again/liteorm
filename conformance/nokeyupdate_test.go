package conformance_test

import (
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type nkuParent struct{ ID, N int64 }

func (nkuParent) TableName() string { return "nku_parents" }

// TestNoKeyUpdateLockAllBackends: rows read with ForNoKeyUpdate are locked against another
// ForNoKeyUpdate, a ForUpdate and an update on every backend with row locks. Where the dialect
// has the weaker lock a row that refers to a locked one can be inserted meanwhile, which
// ForUpdate prevents.
func TestNoKeyUpdateLockAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			feats := b.db.Dialect().Features()
			if !feats.Has(dialect.FeatRowLocking) {
				if _, err := query.Select[nkuParent](b.db).ForNoKeyUpdate().All(ctx); !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("ForNoKeyUpdate without row locks = %v, want ErrUnsupported", err)
				}
				return
			}
			drop := []string{"DROP TABLE IF EXISTS nku_children", "DROP TABLE IF EXISTS nku_parents"}
			execAll(t, b.db, append(drop,
				"CREATE TABLE nku_parents (id INTEGER NOT NULL PRIMARY KEY, n INTEGER NOT NULL)",
				"CREATE TABLE nku_children (id INTEGER NOT NULL PRIMARY KEY, parent_id INTEGER NOT NULL, FOREIGN KEY (parent_id) REFERENCES nku_parents (id))",
				"INSERT INTO nku_parents (id, n) VALUES (1, 0), (2, 0)")...)
			t.Cleanup(func() { execAll(t, b.db, drop...) })
			type lock = func(*query.SelectBuilder[nkuParent]) *query.SelectBuilder[nkuParent]
			noKey, update := (*query.SelectBuilder[nkuParent]).ForNoKeyUpdate, (*query.SelectBuilder[nkuParent]).ForUpdate
			first := func(sess liteorm.Session) *query.SelectBuilder[nkuParent] {
				return query.Select[nkuParent](sess).Filter(query.Col[int64]("id").Eq(1))
			}
			begin := func(t *testing.T) *liteorm.Tx {
				t.Helper()
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			// blocked reports whether stmt waits for a lock, and rolls it back.
			blocked := func(t *testing.T, stmt string) bool {
				t.Helper()
				tx := begin(t)
				wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
				_, err := tx.Exec(wait, stmt)
				if err != nil && wait.Err() == nil {
					t.Fatalf("%s: %v", stmt, err)
				}
				_ = tx.Rollback(ctx)
				return err != nil
			}

			// try reads the rows of q in a transaction of its own that it ends at once: a pool of
			// Postgres has as few as four connections.
			try := func(t *testing.T, q func(sess liteorm.Session) *query.SelectBuilder[nkuParent]) ([]nkuParent, error) {
				t.Helper()
				tx := begin(t)
				defer func() { _ = tx.Rollback(ctx) }()
				return q(tx).All(ctx)
			}

			t.Run("locks", func(t *testing.T) {
				if got, err := noKey(first(begin(t))).All(ctx); err != nil || len(got) != 1 {
					t.Fatalf("ForNoKeyUpdate = %v, %v; want row 1", got, err)
				}
				for name, l := range map[string]lock{"ForNoKeyUpdate": noKey, "ForUpdate": update} {
					_, err := try(t, func(sess liteorm.Session) *query.SelectBuilder[nkuParent] { return l(first(sess)).NoWait() })
					if !errors.Is(err, liteorm.ErrLockTimeout) {
						t.Errorf("%s of a locked row = %v, want ErrLockTimeout", name, err)
					}
				}
				got, err := try(t, func(sess liteorm.Session) *query.SelectBuilder[nkuParent] {
					return query.Select[nkuParent](sess).ForNoKeyUpdate().SkipLocked()
				})
				if err != nil || len(got) != 1 || got[0].ID != 2 {
					t.Errorf("ForNoKeyUpdate().SkipLocked() = %v, %v; want row 2", got, err)
				}
				if !blocked(t, "UPDATE nku_parents SET n = 9 WHERE id = 1") {
					t.Error("a locked row was updated by another transaction")
				}
			})
			for _, c := range []struct {
				name string
				lock lock
				free bool // a row that refers to the locked one can be inserted
			}{
				// An update lock of SQL Server lets others read the row, which is all that a foreign key needs.
				{"ForNoKeyUpdate", noKey, feats.Has(dialect.FeatNoKeyUpdate) || feats.Has(dialect.FeatRowLockHint)},
				{"ForUpdate", update, feats.Has(dialect.FeatRowLockHint)},
			} {
				t.Run("child insert under "+c.name, func(t *testing.T) {
					if _, err := c.lock(first(begin(t))).All(ctx); err != nil {
						t.Fatal(err)
					}
					if got := blocked(t, "INSERT INTO nku_children (id, parent_id) VALUES (1, 1)"); got == c.free {
						t.Errorf("the insert waited = %v, want %v", got, !c.free)
					}
				})
			}
		})
	}
}

// TestKeyShareLockAllBackends: a row read with ForKeyShare can't be deleted by another
// transaction, and is locked against ForUpdate. Where the dialect has the weaker lock it can
// be updated meanwhile, and read with ForNoKeyUpdate, which ForShare prevents.
func TestKeyShareLockAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			feats := b.db.Dialect().Features()
			if !feats.Has(dialect.FeatRowLocking) {
				if _, err := query.Select[nkuParent](b.db).ForKeyShare().All(ctx); !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("ForKeyShare without row locks = %v, want ErrUnsupported", err)
				}
				return
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS nku_children", "DROP TABLE IF EXISTS nku_parents",
				"CREATE TABLE nku_parents (id INTEGER NOT NULL PRIMARY KEY, n INTEGER NOT NULL)",
				"INSERT INTO nku_parents (id, n) VALUES (1, 0), (2, 0)")
			t.Cleanup(func() { execAll(t, b.db, "DROP TABLE IF EXISTS nku_parents") })
			begin := func(t *testing.T) *liteorm.Tx {
				t.Helper()
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return tx
			}
			first := func(sess liteorm.Session) *query.SelectBuilder[nkuParent] {
				return query.Select[nkuParent](sess).Filter(query.Col[int64]("id").Eq(1))
			}
			// free reports whether stmt runs without waiting for a lock, and rolls it back.
			free := func(t *testing.T, stmt string) bool {
				t.Helper()
				tx := begin(t)
				wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
				_, err := tx.Exec(wait, stmt)
				if err != nil && wait.Err() == nil {
					t.Fatalf("%s: %v", stmt, err)
				}
				_ = tx.Rollback(ctx)
				return err == nil
			}
			weak := feats.Has(dialect.FeatNoKeyUpdate)
			for _, c := range []struct {
				name    string
				lock    func(*query.SelectBuilder[nkuParent]) *query.SelectBuilder[nkuParent]
				updates bool // another transaction can update the row
			}{
				{"ForKeyShare", (*query.SelectBuilder[nkuParent]).ForKeyShare, weak},
				{"ForShare", (*query.SelectBuilder[nkuParent]).ForShare, false},
			} {
				t.Run(c.name, func(t *testing.T) {
					if got, err := c.lock(first(begin(t))).All(ctx); err != nil || len(got) != 1 {
						t.Fatalf("%v, %v; want row 1", got, err)
					}
					if got, err := c.lock(first(begin(t))).NoWait().All(ctx); err != nil || len(got) != 1 {
						t.Errorf("a second one = %v, %v; want row 1", got, err)
					}
					if got := free(t, "UPDATE nku_parents SET n = 9 WHERE id = 1"); got != c.updates {
						t.Errorf("another transaction can update the row = %v, want %v", got, c.updates)
					}
					if free(t, "DELETE FROM nku_parents WHERE id = 1") {
						t.Error("another transaction deleted the row")
					}
					if feats.Has(dialect.FeatRowLockHint) {
						return // SQL Server grants an update lock beside a shared one
					}
					if _, err := first(begin(t)).ForUpdate().NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
						t.Errorf("ForUpdate = %v, want ErrLockTimeout", err)
					}
					if _, err := first(begin(t)).ForNoKeyUpdate().NoWait().All(ctx); (err == nil) != c.updates {
						t.Errorf("ForNoKeyUpdate = %v, want it granted: %v", err, c.updates)
					}
				})
			}
		})
	}
}
