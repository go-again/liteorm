package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
)

// TestTxOptionsAllBackends: every standard isolation level begins a
// transaction on every backend; an unknown level is an error from BeginTx; a
// deferrable transaction runs on Postgres and is an error elsewhere.
func TestTxOptionsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			for _, lvl := range []liteorm.IsoLevel{"", liteorm.LevelReadUncommitted, liteorm.LevelReadCommitted, liteorm.LevelRepeatableRead, liteorm.LevelSerializable} {
				tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: lvl})
				if err != nil {
					t.Errorf("BeginTx(%q): %v", lvl, err)
					continue
				}
				if b.name == "postgres" && lvl != "" {
					if got := showSetting(t, tx, "transaction_isolation"); got != string(lvl) {
						t.Errorf("BeginTx(%q): transaction_isolation = %q", lvl, got)
					}
				}
				if _, err := tx.ExecContext(ctx, "SELECT 1"); err != nil {
					t.Errorf("BeginTx(%q): %v", lvl, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Errorf("BeginTx(%q): commit: %v", lvl, err)
				}
			}

			for _, lvl := range []liteorm.IsoLevel{"bogus", "SERIALIZABLE"} {
				if tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: lvl}); err == nil {
					_ = tx.Rollback(ctx)
					t.Errorf("BeginTx(%q) succeeded, want an error", lvl)
				}
			}

			if b.name != "postgres" {
				if tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{Deferrable: true}); err == nil {
					_ = tx.Rollback(ctx)
					t.Error("a deferrable transaction began, want an error")
				}
				return
			}
			tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable, ReadOnly: true, Deferrable: true})
			if err != nil {
				t.Fatalf("deferrable BeginTx: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for setting, want := range map[string]string{
				"transaction_isolation":  "serializable",
				"transaction_read_only":  "on",
				"transaction_deferrable": "on",
			} {
				if got := showSetting(t, tx, setting); got != want {
					t.Errorf("%s = %q, want %q", setting, got, want)
				}
			}
		})
	}
}

// showSetting reads a Postgres run-time setting inside tx.
func showSetting(t *testing.T, tx *liteorm.BoundTx, name string) string {
	t.Helper()
	rows, err := tx.QueryContext(context.Background(), "SHOW "+name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var v string
	if rows.Next() {
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
	}
	return v
}
