package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/migrate"
)

const nvLedger = "nv_ledger"

// nvMigs returns the migrations from..to. Each makes a table and logs its version.
func nvMigs(from, to uint64) []migrate.Migration {
	var migs []migrate.Migration
	for v := from; v <= to; v++ {
		up := fmt.Sprintf("CREATE TABLE nv_%d (id INTEGER NOT NULL);\nINSERT INTO nv_log (v) VALUES (%d);", v, v)
		if v == 1 {
			up = "CREATE TABLE nv_log (v INTEGER NOT NULL);\n" + up
		}
		migs = append(migs, migrate.Migration{
			Version: v, Name: fmt.Sprint("nv", v), Up: up,
			Down: fmt.Sprintf("DROP TABLE nv_%d;\nDELETE FROM nv_log WHERE v = %d;", v, v),
		})
	}
	return migs
}

func nvNew(sess liteorm.Session, opts ...migrate.Option) *migrate.Migrator {
	return migrate.New(sess, append(opts, migrate.WithLedgerTable(nvLedger))...)
}

func nvDrop(t *testing.T, db *liteorm.DB) {
	t.Helper()
	dropTables(t, db, nvLedger, "nv_log", "nv_1", "nv_2", "nv_3", "nv_4")
}

// wantNewer checks that err is the refusal of a ledger at version, migrate.ErrDatabaseAhead,
// with what it says of the list.
func wantNewer(t *testing.T, err error, version int, list string) {
	t.Helper()
	for _, part := range []string{"migrate: ", nvLedger, fmt.Sprintf("at version %d,", version), list, "WithNewerVersionAllowed"} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("error %v, want one with %q", err, part)
			return
		}
	}
	if !errors.Is(err, migrate.ErrDatabaseAhead) {
		t.Errorf("%v doesn't match migrate.ErrDatabaseAhead", err)
	}
}

// TestDatabaseAheadOfTheMigrations: Up and UpTo refuse a ledger above every migration in
// the list, unless that is allowed, and what doesn't run a migration still works.
func TestDatabaseAheadOfTheMigrations(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			nvDrop(t, b.db)
			t.Cleanup(func() { nvDrop(t, b.db) })
			strict, lenient := nvNew(b.db), nvNew(b.db, migrate.WithNewerVersionAllowed())
			up := func(m *migrate.Migrator, migs []migrate.Migration, target uint64, want int) {
				t.Helper()
				if n, err := m.UpTo(ctx, migs, target); err != nil || n != want {
					t.Errorf("UpTo %d with %d migrations = %d, %v, want %d", target, len(migs), n, err, want)
				}
			}
			up(strict, nil, 9, 0) // nothing to do on a new database
			up(strict, nvMigs(1, 4), 3, 3)
			up(strict, nvMigs(1, 4), 2, 0) // above the target, not above the list
			up(strict, nvMigs(3, 3), 9, 0) // the early ones were taken off the list
			up(strict, nvMigs(1, 3), 9, 0)

			for _, c := range []struct {
				migs []migrate.Migration
				list string
			}{{nvMigs(1, 2), "ends at 2"}, {nvMigs(2, 2), "ends at 2"}, {nil, "is empty"}} {
				n, err := strict.Up(ctx, c.migs)
				wantNewer(t, err, 3, c.list)
				_, err = strict.UpTo(ctx, c.migs, 1)
				wantNewer(t, err, 3, c.list)
				if n != 0 {
					t.Errorf("Up = %d", n)
				}
				up(lenient, c.migs, 9, 0)
				up(lenient, c.migs, 1, 0)
				// Only the program that has the migration can undo it.
				for _, m := range []*migrate.Migrator{strict, lenient} {
					if n, err := m.Rollback(ctx, c.migs); err == nil || n != 0 || !strings.Contains(err.Error(), "version 3") || errors.Is(err, migrate.ErrDatabaseAhead) {
						t.Errorf("Rollback = %d, %v", n, err)
					}
					if n, err := m.DownTo(ctx, c.migs, 1); err == nil || n != 0 || !strings.Contains(err.Error(), "version 3") {
						t.Errorf("DownTo = %d, %v", n, err)
					}
					if n, err := m.DownTo(ctx, c.migs, 3); err != nil || n != 0 {
						t.Errorf("DownTo the ledger's version = %d, %v", n, err)
					}
				}
				st, err := strict.Status(ctx, c.migs)
				if err != nil || len(st) != len(c.migs) {
					t.Errorf("Status = %v, %v", st, err)
				}
				for _, s := range st {
					if !s.Applied {
						t.Errorf("Status = %v", st)
					}
				}
			}
			wantVersion(t, strict, 3, false)

			// In the caller's transaction too.
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				_, err := nvNew(tx).Up(ctx, nvMigs(1, 2))
				wantNewer(t, err, 3, "ends at 2")
				_, err = nvNew(tx, migrate.WithNewerVersionAllowed()).Up(ctx, nvMigs(1, 2))
				return err
			}); err != nil {
				t.Error(err)
			}

			// A dirty ledger comes first, allowed or not.
			execAll(t, b.db, "UPDATE "+nvLedger+" SET dirty = "+map[bool]string{true: "TRUE", false: "1"}[b.id == "postgres"])
			for _, m := range []*migrate.Migrator{strict, lenient} {
				_, err := m.Up(ctx, nvMigs(1, 2))
				if de, ok := errors.AsType[*migrate.DirtyError](err); !ok || de.Version != 3 || errors.Is(err, migrate.ErrDatabaseAhead) {
					t.Errorf("Up on a dirty ledger: %v", err)
				}
			}
		})
	}
}

// TestMigrationsMoveAheadDuringRun: a newer program takes the ledger past the end of the
// list between two steps of an older one, whose Up then ends as if it had started later.
func TestMigrationsMoveAheadDuringRun(t *testing.T) {
	ctx := context.Background()
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint("allowed=", allowed), func(t *testing.T) {
			// Deferred transactions take no lock when they begin, which leaves the newer
			// program room to write before the older one's second step.
			dsn := "file:" + filepath.Join(t.TempDir(), "ahead.db") + "?_txlock=deferred"
			newer, err := sqlite.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer newer.Close()
			updates := 0
			older, err := sqlite.Open(ctx, dsn, liteorm.WithObserver(statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
				if strings.HasPrefix(ev.SQL, "UPDATE") {
					// Each step writes the ledger before and after its statements.
					if updates++; updates == 3 {
						if n, err := nvNew(newer).Up(context.Background(), nvMigs(1, 4)); err != nil || n != 3 {
							t.Errorf("the newer program: %d, %v", n, err)
						}
					}
				}
				return ctx
			})))
			if err != nil {
				t.Fatal(err)
			}
			defer older.Close()
			var opts []migrate.Option
			if allowed {
				opts = append(opts, migrate.WithNewerVersionAllowed())
			}
			n, err := nvNew(older, opts...).Up(ctx, nvMigs(1, 3))
			if n != 1 {
				t.Errorf("Up = %d, want the one step it ran", n)
			}
			if !allowed {
				wantNewer(t, err, 4, "ends at 3")
			} else if err != nil {
				t.Error(err)
			}
			if updates != 3 {
				t.Errorf("%d writes of the ledger, want 3", updates)
			}
			wantVersion(t, nvNew(newer), 4, false)
		})
	}
}

// TestRollingUpdate: old and new instances of a program start together on one database.
// Every migration runs once, whoever runs it, and the old ones start with
// WithNewerVersionAllowed whatever the new ones have done by then. Where the DDL commits by
// itself the steps of several runners don't take turns, so there one new instance
// migrates a database that the old program had migrated, and old ones start meanwhile.
func TestRollingUpdate(t *testing.T) {
	const (
		rounds    = 6
		instances = 6
	)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nv.db")
	var handles [][]liveDB
	for range instances {
		handles = append(handles, liveBackendsWith(t, path))
	}
	oldMigs, newMigs := nvMigs(1, 2), nvMigs(1, 4)
	for i, b := range handles[0] {
		t.Run(string(b.id), func(t *testing.T) {
			takeTurns := b.db.Dialect().Features().Has(dialect.FeatTransactionalDDL)
			t.Cleanup(func() { nvDrop(t, b.db) })
			for round := range rounds {
				nvDrop(t, b.db)
				before := 0
				if !takeTurns || round%2 == 1 {
					var err error
					if before, err = nvNew(b.db).Up(ctx, oldMigs); err != nil || before != 2 {
						t.Fatalf("the old program's first start: %d, %v", before, err)
					}
				}
				counts, errs := make([]int, instances), make([]error, instances)
				isNew := func(n int) bool { return n == 0 || takeTurns && n%3 == 0 }
				allowed := func(n int) bool { return n%3 != 2 }
				start := make(chan struct{})
				var wg sync.WaitGroup
				for n := range instances {
					db := handles[n][i].db
					var opts []migrate.Option
					if !isNew(n) && allowed(n) {
						opts = append(opts, migrate.WithNewerVersionAllowed())
					}
					migs := oldMigs
					if isNew(n) {
						migs = newMigs
					}
					wg.Go(func() {
						<-start
						counts[n], errs[n] = nvNew(db, opts...).Up(ctx, append([]migrate.Migration(nil), migs...))
					})
				}
				close(start)
				wg.Wait()
				total := before
				for n, err := range errs {
					total += counts[n]
					_, dirty := errors.AsType[*migrate.DirtyError](err)
					switch {
					case err == nil:
					case !isNew(n) && !takeTurns && dirty: // started while a step was running
					case !isNew(n) && !allowed(n) && strings.Contains(err.Error(), "ends at 2"):
					default:
						t.Errorf("round %d, instance %d: %v", round, n, err)
					}
				}
				if total != 4 {
					t.Errorf("round %d: %d steps ran, want 4: %v", round, total, counts)
				}
				if n := countRows(t, b.db, "nv_log"); n != 4 {
					t.Errorf("round %d: %d steps in the log, want 4", round, n)
				}
				wantVersion(t, nvNew(b.db), 4, false)

				// The old program starts once more, and so it does after the update was
				// taken back without its migrations.
				if n, err := nvNew(b.db, migrate.WithNewerVersionAllowed()).Up(ctx, oldMigs); err != nil || n != 0 {
					t.Errorf("round %d: a later start of the old program: %d, %v", round, n, err)
				}
				_, err := nvNew(b.db).Up(ctx, oldMigs)
				wantNewer(t, err, 4, "ends at 2")
			}
		})
	}
}
