package sqlite_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// TestTime_NamedZoneKeepsInstant: a time in a named non-UTC zone, bound as a
// time.Time, a *time.Time or a sql.NullTime, on the pool, a pinned connection or
// a transaction, reads back as the same instant, and a filter on that instant in
// any zone matches it.
func TestTime_NamedZoneKeepsInstant(t *testing.T) {
	ctx := context.Background()
	plus2 := time.FixedZone("plus2", 2*60*60)
	minus5 := time.FixedZone("minus5", -5*60*60)
	at := time.Date(2026, 3, 4, 5, 6, 7, 800, plus2)
	sessions := map[string]func(db *liteorm.DB, fn func(q liteorm.Querier) error) error{
		"pool": func(db *liteorm.DB, fn func(q liteorm.Querier) error) error { return fn(db) },
		"pinned": func(db *liteorm.DB, fn func(q liteorm.Querier) error) error {
			return db.RunPinned(ctx, func(p *liteorm.DB) error { return fn(p) })
		},
		"transaction": func(db *liteorm.DB, fn func(q liteorm.Querier) error) error {
			return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return fn(tx) })
		},
	}
	for name, run := range sessions {
		t.Run(name, func(t *testing.T) {
			db := openMemory(t)
			if _, err := db.ExecContext(ctx, "CREATE TABLE stamps (id INTEGER PRIMARY KEY, at TIMESTAMP, ptr TIMESTAMP, null_at TIMESTAMP)"); err != nil {
				t.Fatal(err)
			}
			err := run(db, func(q liteorm.Querier) error {
				_, err := q.ExecContext(ctx, "INSERT INTO stamps (id, at, ptr, null_at) VALUES (?, ?, ?, ?)",
					1, at, &at, sql.NullTime{Time: at, Valid: true})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.QueryContext(ctx, "SELECT at, ptr, null_at FROM stamps WHERE id = 1")
			if err != nil {
				t.Fatal(err)
			}
			var got, ptr time.Time
			var null sql.NullTime
			if !rows.Next() {
				t.Fatal("no row")
			}
			if err := rows.Scan(&got, &ptr, &null); err != nil {
				_ = rows.Close()
				t.Fatalf("scan: %v", err)
			}
			_ = rows.Close()
			if !got.Equal(at) || !ptr.Equal(at) || !null.Valid || !null.Time.Equal(at) {
				t.Errorf("read back %v / %v / %v, want the instant %v", got, ptr, null, at.UTC())
			}
			for _, v := range []time.Time{at, at.UTC(), at.In(minus5)} {
				if n := countWhere(t, db, "SELECT count(*) FROM stamps WHERE at = ?", v); n != 1 {
					t.Errorf("filter at = %v matched %d rows, want 1", v, n)
				}
			}
		})
	}
}

func countWhere(t *testing.T, q liteorm.Querier, query string, args ...any) int {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	if !rows.Next() {
		t.Fatal("no row")
	}
	if err := rows.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
