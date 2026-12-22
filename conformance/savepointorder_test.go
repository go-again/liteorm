package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
)

// TestOverlappingSavepoints: two savepoints of one transaction open at the same
// time are distinct, and ending the older one ends the newer one with it, as
// SQL defines. The newer handle then reports sql.ErrTxDone instead of running
// in the enclosing transaction, which stays usable.
func TestOverlappingSavepoints(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS sp_rows", "CREATE TABLE sp_rows (id INT PRIMARY KEY)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS sp_rows") })

			insert := func(t *testing.T, q liteorm.Querier, id string) {
				t.Helper()
				if _, err := q.ExecContext(ctx, "INSERT INTO sp_rows (id) VALUES ("+id+")"); err != nil {
					t.Fatalf("insert %s: %v", id, err)
				}
			}
			for _, tc := range []struct {
				name string
				end  func(older, newer *liteorm.BoundTx) error
				want []int64
				// bothEnded is whether the newer savepoint is done too.
				bothEnded bool
			}{
				{"roll back the older", func(older, _ *liteorm.BoundTx) error { return older.Rollback(ctx) }, []int64{1, 4}, true},
				{"commit the older", func(older, _ *liteorm.BoundTx) error { return older.Commit(ctx) }, []int64{1, 2, 3, 4}, true},
				{"roll back the newer", func(_, newer *liteorm.BoundTx) error { return newer.Rollback(ctx) }, []int64{1, 2, 4}, false},
				{"commit the newer, roll back the older", func(older, newer *liteorm.BoundTx) error {
					return errors.Join(newer.Commit(ctx), older.Rollback(ctx))
				}, []int64{1, 4}, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM sp_rows")
					tx, err := b.db.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					insert(t, tx, "1")
					older, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					insert(t, older, "2")
					newer, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					insert(t, newer, "3")
					if err := tc.end(older, newer); err != nil {
						t.Fatal(err)
					}

					_, execErr := newer.ExecContext(ctx, "INSERT INTO sp_rows (id) VALUES (9)")
					_, queryErr := newer.QueryContext(ctx, "SELECT id FROM sp_rows")
					_, beginErr := newer.Begin(ctx)
					for op, err := range map[string]error{
						"ExecContext": execErr, "QueryContext": queryErr, "Begin": beginErr,
						"Commit": newer.Commit(ctx), "Rollback": newer.Rollback(ctx),
					} {
						if !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("%s on the ended newer savepoint = %v, want sql.ErrTxDone", op, err)
						}
					}
					if err := older.Commit(ctx); errors.Is(err, sql.ErrTxDone) != tc.bothEnded {
						t.Errorf("Commit of the older savepoint = %v, want it ended: %v", err, tc.bothEnded)
					}

					insert(t, tx, "4")
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if got := queryInts(t, b.db, "SELECT id FROM sp_rows ORDER BY id"); !slices.Equal(got, tc.want) {
						t.Errorf("rows %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

// TestSavepointRollbackAfterCommit: the deferred-Rollback idiom is harmless on
// a savepoint: Rollback after Commit undoes nothing and reports sql.ErrTxDone.
func TestSavepointRollbackAfterCommit(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS sp_done", "CREATE TABLE sp_done (id INT PRIMARY KEY)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS sp_done") })
			tx, err := b.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sp.ExecContext(ctx, "INSERT INTO sp_done (id) VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			if err := sp.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := sp.Rollback(ctx); !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("Rollback after Commit = %v, want sql.ErrTxDone", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); !errors.Is(err, sql.ErrTxDone) {
				t.Errorf("a second Commit of the transaction = %v, want sql.ErrTxDone", err)
			}
			if n := queryInt(t, b.db, "SELECT COUNT(*) FROM sp_done"); n != 1 {
				t.Errorf("%d rows, want the committed savepoint's 1", n)
			}
		})
	}
}

func queryInts(t *testing.T, q liteorm.Querier, query string) []int64 {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
