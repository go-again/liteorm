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
			begin := func(t *testing.T) *liteorm.BoundTx {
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

			t.Run("locks", func(t *testing.T) {
				if got, err := noKey(first(begin(t))).All(ctx); err != nil || len(got) != 1 {
					t.Fatalf("ForNoKeyUpdate = %v, %v; want row 1", got, err)
				}
				for name, l := range map[string]lock{"ForNoKeyUpdate": noKey, "ForUpdate": update} {
					if _, err := l(first(begin(t))).NoWait().All(ctx); !errors.Is(err, liteorm.ErrLockTimeout) {
						t.Errorf("%s of a locked row = %v, want ErrLockTimeout", name, err)
					}
				}
				if got, err := query.Select[nkuParent](begin(t)).ForNoKeyUpdate().SkipLocked().All(ctx); err != nil || len(got) != 1 || got[0].ID != 2 {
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
