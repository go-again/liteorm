package conformance_test

import (
	"context"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
)

// TestTxOptionsAllBackends: every standard isolation level begins a
// transaction on every backend; an unknown level is an error from BeginTx;
// LevelSnapshot begins a snapshot transaction on a backend with a SNAPSHOT
// level (SQL Server) and is an error elsewhere; a deferrable transaction runs on
// Postgres and is an error elsewhere.
func TestTxOptionsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			for _, lvl := range []liteorm.IsoLevel{"", liteorm.LevelReadUncommitted, liteorm.LevelReadCommitted, liteorm.LevelRepeatableRead, liteorm.LevelSerializable} {
				tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: lvl})
				if err != nil {
					t.Errorf("BeginTx(%q): %v", lvl, err)
					continue
				}
				if b.id == conformance.BackendPostgres && lvl != "" {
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

			tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.LevelSnapshot})
			switch {
			case !b.db.Dialect().Features().Has(dialect.FeatSnapshotIsolation):
				if err == nil {
					_ = tx.Rollback(ctx)
					t.Error("BeginTx(LevelSnapshot) succeeded, want an error")
				}
			case err != nil:
				t.Errorf("BeginTx(LevelSnapshot): %v", err)
			default:
				// 5 is SNAPSHOT in sys.dm_exec_sessions.transaction_isolation_level.
				// A database that does not allow snapshot isolation fails the
				// first statement instead, so only the begin is checked there.
				if b.id == conformance.BackendMSSQL && queryInt(t, b.db, "SELECT snapshot_isolation_state FROM sys.databases WHERE name = DB_NAME()") == 1 {
					if got := queryInt(t, tx, "SELECT transaction_isolation_level FROM sys.dm_exec_sessions WHERE session_id = @@SPID"); got != 5 {
						t.Errorf("BeginTx(LevelSnapshot): transaction_isolation_level = %d, want 5 (snapshot)", got)
					}
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Errorf("BeginTx(LevelSnapshot): rollback: %v", err)
				}
			}

			if b.id != conformance.BackendPostgres {
				if tx, err := b.db.BeginTx(ctx, liteorm.TxOptions{Deferrable: true}); err == nil {
					_ = tx.Rollback(ctx)
					t.Error("a deferrable transaction began, want an error")
				}
				return
			}
			tx, err = b.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable, ReadOnly: true, Deferrable: true})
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
