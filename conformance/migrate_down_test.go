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
	"liteorm.org/migrate"
)

const mdLedger = "md_ledger"

// mdMigs returns three migrations, each of which makes a table with a row and drops it again.
func mdMigs(noTx bool) []migrate.Migration {
	var migs []migrate.Migration
	for v := uint64(1); v <= 3; v++ {
		migs = append(migs, migrate.Migration{
			Version: v, Name: fmt.Sprint("md", v), UpNoTx: noTx, DownNoTx: noTx,
			Up:   fmt.Sprintf("CREATE TABLE md_%d (id INTEGER NOT NULL); INSERT INTO md_%d (id) VALUES (1);", v, v),
			Down: fmt.Sprintf("DROP TABLE md_%d;", v),
		})
	}
	return migs
}

func mdNew(sess liteorm.Session) *migrate.Migrator {
	return migrate.New(sess, migrate.WithLedgerTable(mdLedger))
}

// mdAt brings a database without these tables to version.
func mdAt(t *testing.T, db *liteorm.DB, version uint64) {
	t.Helper()
	dropTables(t, db, mdLedger, "md_1", "md_2", "md_3")
	if _, err := mdNew(db).UpTo(context.Background(), mdMigs(false), version); err != nil {
		t.Fatal(err)
	}
}

// mdWant checks that the ledger is clean at version and that the tables are those of it.
func mdWant(t *testing.T, db *liteorm.DB, version uint64) {
	t.Helper()
	wantVersion(t, mdNew(db), version, false)
	assertTables(t, db, map[string]bool{"md_1": version >= 1, "md_2": version >= 2, "md_3": version >= 3})
}

// TestRunnerPassedByAnother: another runner does the same work after this one has read the
// ledger and before its first step begins, at whichever statement. This one then finds nothing
// left to do. In particular its DownTo undoes no step at or below its target.
func TestRunnerPassedByAnother(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "md.db")
	others := liveBackendsWith(t, path)
	var hook func(ev *liteorm.QueryEvent)
	mine := liveBackendsWith(t, path, liteorm.WithObserver(statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
		if hook != nil {
			hook(ev)
		}
		return ctx
	})))
	for i, b := range mine {
		t.Run(string(b.id), func(t *testing.T) {
			other := others[i].db
			t.Cleanup(func() { dropTables(t, other, mdLedger, "md_1", "md_2", "md_3") })
			for _, noTx := range []bool{false, true} {
				for _, c := range []struct {
					name     string
					from, to uint64
					run      func(*migrate.Migrator) (int, error)
				}{
					{"DownTo", 3, 2, func(m *migrate.Migrator) (int, error) { return m.DownTo(ctx, mdMigs(noTx), 2) }},
					{"DownTo two steps", 3, 1, func(m *migrate.Migrator) (int, error) { return m.DownTo(ctx, mdMigs(noTx), 1) }},
					{"Up", 1, 3, func(m *migrate.Migrator) (int, error) { return m.Up(ctx, mdMigs(noTx)) }},
				} {
					for at, last := 1, false; !last; at++ {
						mdAt(t, other, c.from)
						n := 0
						hook = func(ev *liteorm.QueryEvent) {
							if n++; n != at {
								return
							}
							hook = nil
							last = ev.Op == liteorm.OpBegin || strings.HasPrefix(ev.SQL, "UPDATE")
							if _, err := c.run(mdNew(other)); err != nil {
								t.Errorf("the other: %v", err)
							}
						}
						ran, err := c.run(mdNew(b.db))
						if hook != nil {
							t.Fatalf("%s has fewer than %d statements", c.name, at)
						}
						if err != nil || ran != 0 {
							t.Errorf("%s, noTx %v, passed at statement %d: %d, %v, want 0", c.name, noTx, at, ran, err)
						}
						mdWant(t, other, c.to)
						if t.Failed() {
							return
						}
					}
				}
			}
		})
	}
}

// TestDownToOnDirtyLedger: DownTo refuses a dirty ledger as the others do, also when the
// ledger is at its target or below.
func TestDownToOnDirtyLedger(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, mdLedger, "md_1", "md_2", "md_3") })
			mdAt(t, b.db, 2)
			migs := mdMigs(true)
			migs[1].Down = "DROP TABLE md_2; DROP TABLE md_none"
			m := mdNew(b.db)
			n, err := m.DownTo(ctx, migs, 1)
			if err == nil || n != 0 || !strings.Contains(err.Error(), `migration 2 "md2" (down)`) {
				t.Errorf("DownTo with a statement that fails = %d, %v", n, err)
			}
			wantVersion(t, m, 2, true)
			for target := range uint64(4) {
				n, err := m.DownTo(ctx, migs, target)
				if de, ok := errors.AsType[*migrate.DirtyError](err); !ok || de.Version != 2 || n != 0 {
					t.Errorf("DownTo %d on a dirty ledger = %d, %v, want a *DirtyError at 2", target, n, err)
				}
			}
		})
	}
}

// TestDownToRefusesFirst: DownTo runs none of its steps when one of them can't run as asked.
func TestDownToRefusesFirst(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, mdLedger, "md_1", "md_2", "md_3") })
			mdAt(t, b.db, 3)
			migs := mdMigs(false)
			migs[1].DownNoTx = true
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				if n, err := mdNew(tx).DownTo(ctx, migs, 0); err == nil || n != 0 || !strings.Contains(err.Error(), `migration 2 "md2" (down)`) {
					t.Errorf("DownTo in a transaction with a no-transaction step = %d, %v", n, err)
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
			mdWant(t, b.db, 3)

			migs = mdMigs(false)
			migs[0].Down = "-- +goose StatementBegin\nDROP TABLE md_1;" // without its end
			if n, err := mdNew(b.db).DownTo(ctx, migs, 0); err == nil || n != 0 || !strings.Contains(err.Error(), `migration 1 "md1" (down)`) {
				t.Errorf("DownTo with a script that can't be read = %d, %v", n, err)
			}
			mdWant(t, b.db, 3)

			// It gets as far as an irreversible step, whatever comes below that.
			migs[1].Down = ""
			if n, err := mdNew(b.db).DownTo(ctx, migs, 0); err == nil || n != 1 || !strings.Contains(err.Error(), "irreversible") {
				t.Errorf("DownTo with an irreversible step = %d, %v", n, err)
			}
			mdWant(t, b.db, 2)
		})
	}
}

// TestRunnersOnKeyedLedger: several runners take turns on a ledger table whose primary key is
// the version, as golang-migrate makes it, up and down. Each step runs once, nobody takes the
// ledger for a dirty or an empty one, and who only reads it meanwhile sees the versions in
// their order.
func TestRunnersOnKeyedLedger(t *testing.T) {
	const runners, rounds = 3, 15
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "md.db")
	var handles [][]liveDB
	for range runners {
		handles = append(handles, liveBackendsWith(t, path))
	}
	for i, b := range handles[0] {
		if !b.db.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
			continue // there the steps don't take turns
		}
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { dropTables(t, b.db, mdLedger, "md_1", "md_2", "md_3") }
			t.Cleanup(drop)
			for range rounds {
				drop()
				execAll(t, b.db, "CREATE TABLE "+mdLedger+" (version BIGINT NOT NULL PRIMARY KEY, dirty "+map[bool]string{true: "BIT", false: "BOOLEAN"}[b.id == "mssql"]+" NOT NULL)")
				for _, down := range []bool{false, true} {
					counts, errs := make([]int, runners), make([]error, runners)
					stop := make(chan struct{})
					var wg, reader sync.WaitGroup
					reader.Go(func() {
						for last, first := uint64(0), true; ; first = false {
							select {
							case <-stop:
								return
							default:
							}
							v, dirty, err := mdNew(b.db).Version(ctx)
							if err != nil || dirty || !first && v != last && (v < last) != down {
								t.Errorf("down %v: the version is %d, %v, %v after %d", down, v, dirty, err, last)
								return
							}
							last = v
						}
					})
					for n := range runners {
						wg.Go(func() {
							m := mdNew(handles[n][i].db)
							if down {
								counts[n], errs[n] = m.DownTo(ctx, mdMigs(false), 0)
							} else {
								counts[n], errs[n] = m.Up(ctx, mdMigs(false))
							}
						})
					}
					wg.Wait()
					close(stop)
					reader.Wait()
					total := 0
					for n, err := range errs {
						total += counts[n]
						if err != nil {
							t.Errorf("down %v, runner %d: %v", down, n, err)
						}
					}
					if total != 3 {
						t.Errorf("down %v: %d steps, want 3: %v", down, total, counts)
					}
					mdWant(t, b.db, map[bool]uint64{true: 0, false: 3}[down])
					if t.Failed() {
						return
					}
				}
			}
		})
	}
}

// TestRunnersMakeTheLedger: runners that start together on a database without a ledger make
// one table with one row, and none of them fails.
func TestRunnersMakeTheLedger(t *testing.T) {
	const runners, rounds = 4, 20
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "md.db")
	var handles [][]liveDB
	for range runners {
		handles = append(handles, liveBackendsWith(t, path))
	}
	for i, b := range handles[0] {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, mdLedger) })
			for round := range rounds {
				dropTables(t, b.db, mdLedger)
				start := make(chan struct{})
				var wg sync.WaitGroup
				for n := range runners {
					wg.Go(func() {
						<-start
						if v, dirty, err := mdNew(handles[n][i].db).Version(ctx); v != 0 || dirty || err != nil {
							t.Errorf("round %d, runner %d: %d, %v, %v", round, n, v, dirty, err)
						}
					})
				}
				close(start)
				wg.Wait()
				if n := countRows(t, b.db, mdLedger); n != 1 {
					t.Errorf("round %d: the ledger has %d rows", round, n)
				}
			}
		})
	}
}

// TestDownToBelowTheList: with early migrations taken off the list, DownTo records the version
// it was asked for, and a program with the full list goes on from there.
func TestDownToBelowTheList(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, mdLedger, "md_1", "md_2", "md_3") })
			m := mdNew(b.db)
			for _, noTx := range []bool{false, true} {
				mdAt(t, b.db, 3)
				if n, err := m.DownTo(ctx, mdMigs(noTx)[1:], 1); err != nil || n != 2 {
					t.Fatalf("noTx %v: DownTo(1) = %d, %v; want 2", noTx, n, err)
				}
				mdWant(t, b.db, 1)
				if n, err := m.DownTo(ctx, mdMigs(noTx)[1:], 1); err != nil || n != 0 {
					t.Errorf("noTx %v: DownTo(1) again = %d, %v; want 0", noTx, n, err)
				}
				if n, err := m.DownTo(ctx, mdMigs(noTx)[1:], 0); err == nil || n != 0 {
					t.Errorf("noTx %v: DownTo(0) without the migration to undo = %d, %v; want an error", noTx, n, err)
				}
				mdWant(t, b.db, 1)
				if n, err := m.Up(ctx, mdMigs(noTx)); err != nil || n != 2 {
					t.Errorf("noTx %v: Up with the full list = %d, %v; want 2", noTx, n, err)
				}
				mdWant(t, b.db, 3)
			}
		})
	}
}
