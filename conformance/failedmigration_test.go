package conformance_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// sessionSettings are a statement that changes a setting of its connection on each backend,
// and a query that reads it.
var sessionSettings = map[conformance.BackendID][2]string{
	conformance.BackendSQLite:   {"PRAGMA foreign_keys=OFF", "PRAGMA foreign_keys"},
	conformance.BackendPostgres: {"SET statement_timeout = 54321", "SELECT setting::bigint FROM pg_settings WHERE name = 'statement_timeout'"},
	conformance.BackendMySQL:    {"SET foreign_key_checks = 0", "SELECT @@foreign_key_checks"},
	conformance.BackendMariaDB:  {"SET foreign_key_checks = 0", "SELECT @@foreign_key_checks"},
	conformance.BackendMSSQL:    {"SET LOCK_TIMEOUT 54321", "SELECT CAST(@@LOCK_TIMEOUT AS BIGINT)"},
}

// TestFailedMigrationLeavesNoSetting: no connection of the pool has what a migration outside
// a transaction set before it failed, and the setting reaches the statements after it.
func TestFailedMigrationLeavesNoSetting(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if behindPooler(t, b.db) {
				t.Skip("a pooler keeps the server's connection, with its settings, when a client closes its own")
			}
			set, get := sessionSettings[b.id][0], sessionSettings[b.id][1]
			clean := func() {
				dropTables(t, b.db, "fm_ledger", "fm_history", "fm_children", "fm_parents")
			}
			clean()
			t.Cleanup(clean)
			read := func(sess liteorm.Session) int64 {
				t.Helper()
				v, err := query.Raw[int64](ctx, sess, get)
				if err != nil || len(v) != 1 {
					t.Fatalf("%s: %v, %v", get, v, err)
				}
				return v[0]
			}
			// settings are those of the connections of the pool: more than it keeps idle.
			settings := func(depth int) (got []int64) {
				var pin func(n int)
				pin = func(n int) {
					if err := b.db.RunPinned(ctx, func(conn *liteorm.DB) error {
						got = append(got, read(conn))
						if n > 1 {
							pin(n - 1)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				pin(depth)
				return got
			}
			before := read(b.db)
			check := func(what string) {
				t.Helper()
				for _, got := range settings(3) {
					if got != before {
						t.Errorf("after %s a connection of the pool has the setting %d, want %d", what, got, before)
					}
				}
			}

			steps := []migrate.Migration{{Version: 1, Name: "broken", UpNoTx: true, Up: set + ";\nCREATE TABLE fm_parents (id INTEGER);\nINSERT INTO fm_nowhere (id) VALUES (1);"}}
			_, err := migrate.New(b.db, migrate.WithTable("fm_ledger")).Up(ctx, steps)
			if err == nil {
				t.Fatal("the broken step succeeded")
			}
			check("a step of SQL")
			if ok, err := query.Raw[int64](ctx, b.db, "SELECT count(*) FROM fm_parents"); err != nil || len(ok) != 1 {
				t.Errorf("what the step did before it failed is gone: %v", err)
			}

			changed := before
			_, err = migrate.NewGoMigrator(b.db, migrate.WithHistoryTable("fm_history", "name")).Up(ctx, []migrate.GoMigration{{Name: "broken", NoTx: true, Up: func(ctx context.Context, db liteorm.Transactor) error {
				if _, err := db.ExecContext(ctx, set); err != nil {
					return err
				}
				changed = read(db)
				return boom
			}}})
			if !errors.Is(err, boom) || changed == before {
				t.Fatalf("Up = %v, with the setting at %d", err, changed)
			}
			check("a Go migration")

			// The migration lock of the closed connection is free.
			if l, ok := b.db.Dialect().(dialect.MigrationLocker); ok {
				if err := b.db.RunPinned(ctx, func(conn *liteorm.DB) error {
					got, err := query.Raw[int64](ctx, conn, l.TryLockMigrationsSQL(false))
					if err != nil || len(got) != 1 || got[0] != 1 {
						t.Errorf("the lock: %v, %v; want it free", got, err)
					}
					_, err = conn.ExecContext(ctx, l.UnlockMigrationsSQL())
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
