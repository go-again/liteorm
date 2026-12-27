package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// TestMigrateRunnerLifecycle exercises the runner methods the suite previously
// left untested: Up/UpTo/Rollback/DownTo/Version/Status and the dirty-ledger refusal.
func TestMigrateRunnerLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "mig.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	migs := []migrate.Migration{
		{Version: 1, Name: "t1", Up: "CREATE TABLE t1 (id INTEGER PRIMARY KEY)", Down: "DROP TABLE t1"},
		{Version: 2, Name: "t2", Up: "CREATE TABLE t2 (id INTEGER PRIMARY KEY)", Down: "DROP TABLE t2"},
		{Version: 3, Name: "t3", Up: "CREATE TABLE t3 (id INTEGER PRIMARY KEY)", Down: "DROP TABLE t3"},
	}
	m := migrate.New(db)

	mustVersion := func(want uint64) {
		t.Helper()
		v, dirty, err := m.Version(ctx)
		if err != nil || v != want || dirty {
			t.Fatalf("Version = %d dirty=%v err=%v, want %d clean", v, dirty, err, want)
		}
	}

	if n, err := m.Up(ctx, migs); err != nil || n != 3 {
		t.Fatalf("Up applied %d (err %v), want 3", n, err)
	}
	mustVersion(3)

	st, err := m.Status(ctx, migs)
	if err != nil || len(st) != 3 || !st[2].Applied {
		t.Fatalf("Status = %+v err=%v", st, err)
	}

	if n, err := m.Rollback(ctx, migs); err != nil || n != 1 { // one step: 3 -> 2
		t.Fatalf("Rollback = %d, %v; want 1", n, err)
	}
	mustVersion(2)

	if n, err := m.DownTo(ctx, migs, 0); err != nil || n != 2 { // all the way down
		t.Fatalf("DownTo(0) = %d, %v; want 2", n, err)
	}
	mustVersion(0)
	if n, err := m.Rollback(ctx, migs); err != nil || n != 0 { // nothing applied
		t.Fatalf("Rollback at version 0 = %d, %v; want 0", n, err)
	}
	mustVersion(0)

	if n, err := m.UpTo(ctx, migs, 2); err != nil || n != 2 { // partial up
		t.Fatalf("UpTo applied %d (err %v), want 2", n, err)
	}
	mustVersion(2)
}

// TestMigrateRunnerDirty checks the dirty-flag protocol a no-transaction step
// keeps: a failure leaves the ledger dirty, the next Up refuses, Force recovers.
func TestMigrateRunnerDirty(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)

	bad := []migrate.Migration{
		{Version: 1, Name: "ok", Up: "CREATE TABLE ok (id INTEGER PRIMARY KEY)"},
		{Version: 2, Name: "broken", Up: "THIS IS NOT SQL", UpNoTx: true},
	}
	m := migrate.New(db)
	if _, err := m.Up(ctx, bad); err == nil {
		t.Fatal("a broken migration should fail Up")
	}
	// The ledger is now dirty; a subsequent Up must refuse with DirtyError.
	_, err := m.Up(ctx, bad)
	var de *migrate.DirtyError
	if !errors.As(err, &de) || de.Version != 2 {
		t.Fatalf("after a failed no-transaction step, Up should return *DirtyError at 2, got %v", err)
	}
	// Force clears the dirty flag to a known version.
	if err := m.Force(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, dirty, _ := m.Version(ctx); dirty {
		t.Error("Force must clear the dirty flag")
	}
}

func openSQLite(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "mig.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustExec(t *testing.T, sess liteorm.Session, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := sess.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// sqliteObject reports whether sqlite_master holds an object of the given name.
func sqliteObject(t *testing.T, db *liteorm.DB, name string) bool {
	t.Helper()
	type cnt struct {
		N int64 `db:"n"`
	}
	out, err := query.Raw[cnt](context.Background(), db, "SELECT count(*) AS n FROM sqlite_master WHERE name = ?", name)
	if err != nil {
		t.Fatal(err)
	}
	return out[0].N > 0
}

func wantVersion(t *testing.T, m *migrate.Migrator, v uint64, dirty bool) {
	t.Helper()
	gv, gd, err := m.Version(context.Background())
	if err != nil || gv != v || gd != dirty {
		t.Fatalf("Version = (%d, dirty=%v, %v), want (%d, dirty=%v)", gv, gd, err, v, dirty)
	}
}

// TestMigrateStepRollsBack: a step that fails part-way is rolled back whole —
// its earlier statements are undone and the ledger stays clean at the previous
// version — so a corrected migration set then applies.
func TestMigrateStepRollsBack(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	mustExec(t, db, "CREATE TABLE t (a INTEGER)", "CREATE INDEX idx_old ON t(a)")

	migs, err := migrate.Load(fstest.MapFS{
		"000001_bad.sql": {Data: []byte("DROP INDEX idx_old;\nDROP INDEX idx_nope;")},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := migrate.New(db)
	if n, err := m.Up(ctx, migs); err == nil || n != 0 {
		t.Fatalf("Up = %d, %v; want 0 and an error", n, err)
	}
	wantVersion(t, m, 0, false)
	if !sqliteObject(t, db, "idx_old") {
		t.Fatal("idx_old was dropped by a step that rolled back")
	}

	fixed, err := migrate.Load(fstest.MapFS{"000001_fixed.sql": {Data: []byte("DROP INDEX idx_old;")}})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := m.Up(ctx, fixed); err != nil || n != 1 {
		t.Fatalf("corrected Up = %d, %v; want 1", n, err)
	}
	wantVersion(t, m, 1, false)
	if sqliteObject(t, db, "idx_old") {
		t.Error("idx_old should be gone after the corrected step")
	}
}

// TestMigrateDownRollsBack: a failing down step is rolled back the same way.
func TestMigrateDownRollsBack(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	migs := []migrate.Migration{{
		Version: 1, Name: "a",
		Up:   "CREATE TABLE a (x INTEGER); CREATE INDEX ia ON a(x)",
		Down: "DROP INDEX ia; DROP TABLE nope",
	}}
	m := migrate.New(db)
	if _, err := m.Up(ctx, migs); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rollback(ctx, migs); err == nil {
		t.Fatal("a broken down step should fail")
	}
	wantVersion(t, m, 1, false)
	if !sqliteObject(t, db, "ia") {
		t.Fatal("ia was dropped by a down step that rolled back")
	}

	// The same down step opted out of the transaction keeps the dirty protocol.
	migs[0].DownNoTx = true
	if _, err := m.Rollback(ctx, migs); err == nil {
		t.Fatal("a broken down step should fail")
	}
	wantVersion(t, m, 1, true)
	if sqliteObject(t, db, "ia") {
		t.Error("a no-transaction down step should leave its earlier statements applied")
	}
}

// TestMigrateCallerOwnedTx: a Migrator on a *liteorm.Tx runs inline and
// leaves commit/rollback to the caller.
func TestMigrateCallerOwnedTx(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	mustExec(t, db, "CREATE TABLE t (a INTEGER)", "CREATE INDEX idx_old ON t(a)")
	bad := []migrate.Migration{{Version: 1, Name: "bad", Up: "DROP INDEX idx_old; DROP INDEX idx_nope"}}
	good := []migrate.Migration{{Version: 1, Name: "good", Up: "DROP INDEX idx_old"}}

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.New(tx).Up(ctx, bad); err == nil {
		t.Fatal("Up should fail")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if sqliteObject(t, db, "schema_migrations") {
		t.Error("rolled-back run left a ledger behind")
	}
	if !sqliteObject(t, db, "idx_old") {
		t.Error("rolled-back run changed the schema")
	}

	tx, err = db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := migrate.New(tx).Up(ctx, good); err != nil || n != 1 {
		t.Fatalf("Up in tx = %d, %v; want 1", n, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantVersion(t, migrate.New(db), 1, false)
	if sqliteObject(t, db, "idx_old") {
		t.Error("committed run should have dropped idx_old")
	}
}

// TestMigrateStepError: the error of a failed step names the step once, by its
// file or by its version and name, and still wraps the database's error.
func TestMigrateStepError(t *testing.T) {
	ctx := context.Background()
	files, err := migrate.Load(fstest.MapFS{
		"000001_people.up.sql":   {Data: []byte("CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT UNIQUE)")},
		"000001_people.down.sql": {Data: []byte("INSERT INTO people (name) VALUES ('ada'), ('ada')")},
		"000002_seed.up.sql":     {Data: []byte("INSERT INTO people (name) VALUES ('ada'), ('ada')")},
	})
	if err != nil {
		t.Fatal(err)
	}
	var built []migrate.Migration
	for _, noTx := range []bool{false, true} {
		built = []migrate.Migration{
			{Version: 1, Name: "people", Up: files[0].Up, Down: files[0].Down, DownNoTx: noTx},
			{Version: 2, Name: "seed", Up: files[1].Up, UpNoTx: noTx},
		}
		for _, c := range []struct {
			name     string
			migs     []migrate.Migration
			up, down string
		}{
			{"files", files, "000002_seed.up.sql", "000001_people.down.sql"},
			{"built", built, `migration 2 "seed" (up)`, `migration 1 "people" (down)`},
		} {
			t.Run(fmt.Sprintf("%s/noTx=%v", c.name, noTx), func(t *testing.T) {
				db := openSQLite(t)
				m := migrate.New(db)
				check := func(call string, err error, label string) {
					t.Helper()
					if !errors.Is(err, liteorm.ErrUnique) {
						t.Fatalf("%s = %v, want an error matching ErrUnique", call, err)
					}
					if msg := err.Error(); !strings.HasPrefix(msg, "migrate: "+label+": ") || strings.Count(msg, "migrate:") != 1 {
						t.Errorf("%s = %q, want it to start with %q and say migrate: once", call, msg, "migrate: "+label+": ")
					}
				}
				n, err := m.Up(ctx, c.migs)
				if n != 1 {
					t.Fatalf("Up applied %d steps, want 1", n)
				}
				check("Up", err, c.up)
				if err := m.Force(ctx, 1); err != nil {
					t.Fatal(err)
				}
				_, err = m.Rollback(ctx, c.migs)
				check("Rollback", err, c.down)
			})
		}
	}
}

// TestMigrateRollbackRefusesDirty: Rollback and DownTo leave a dirty ledger, and
// the schema, as they are.
func TestMigrateRollbackRefusesDirty(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	migs := []migrate.Migration{
		{Version: 1, Name: "a", Up: "CREATE TABLE a (x INTEGER)", Down: "DROP TABLE a"},
		{Version: 2, Name: "b", Up: "CREATE TABLE b (x INTEGER); THIS IS NOT SQL", UpNoTx: true, Down: "DROP TABLE b", DownNoTx: true},
	}
	m := migrate.New(db)
	if _, err := m.Up(ctx, migs); err == nil {
		t.Fatal("Up of a broken step should fail")
	}
	wantVersion(t, m, 2, true)
	for name, run := range map[string]func() (int, error){
		"Rollback": func() (int, error) { return m.Rollback(ctx, migs) },
		"DownTo":   func() (int, error) { return m.DownTo(ctx, migs, 0) },
	} {
		n, err := run()
		if de, ok := errors.AsType[*migrate.DirtyError](err); !ok || de.Version != 2 || n != 0 {
			t.Errorf("%s on a dirty ledger = %d, %v; want 0 and a *DirtyError at 2", name, n, err)
		}
	}
	wantVersion(t, m, 2, true)
	if !sqliteObject(t, db, "b") {
		t.Error("the down step ran on a dirty ledger")
	}
}

// TestMigrateDirtyDuringRun: when another runner leaves the ledger dirty after
// this one has read it as clean, the step's own transaction sees the flag and
// refuses to run.
func TestMigrateDirtyDuringRun(t *testing.T) {
	ctx := context.Background()
	migs := []migrate.Migration{
		{Version: 1, Name: "a", Up: "CREATE TABLE a (x INTEGER)", Down: "DROP TABLE a"},
		{Version: 2, Name: "b", Up: "CREATE TABLE b (x INTEGER)", Down: "DROP TABLE b"},
	}
	for name, c := range map[string]struct {
		run  func(*migrate.Migrator) (int, error)
		kept string // the object that shows the step did not run
		want bool   // whether it should exist
	}{
		"Up":       {func(m *migrate.Migrator) (int, error) { return m.Up(ctx, migs) }, "b", false},
		"Rollback": {func(m *migrate.Migrator) (int, error) { return m.Rollback(ctx, migs) }, "a", true},
	} {
		t.Run(name, func(t *testing.T) {
			// Deferred transactions take no lock when they begin, which leaves
			// the other runner room to write inside the window.
			dsn := "file:" + filepath.Join(t.TempDir(), "dirty.db") + "?_txlock=deferred"
			open := func(opts ...liteorm.Option) *liteorm.DB {
				db, err := sqlite.Open(t.Context(), dsn, opts...)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				return db
			}
			other := open()
			if _, err := migrate.New(other).UpTo(ctx, migs, 1); err != nil {
				t.Fatal(err)
			}
			// The other runner's no-transaction step dies after this runner has
			// read the ledger and before the step's first statement, the write
			// that locks the ledger.
			died := false
			db := open(liteorm.WithObserver(statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
				if !died && strings.HasPrefix(ev.SQL, "UPDATE") {
					died = true
					mustExec(t, other, "UPDATE schema_migrations SET version = 1, dirty = 1")
				}
				return ctx
			})))
			n, err := c.run(migrate.New(db))
			if !died {
				t.Fatal("the hook never ran")
			}
			if de, ok := errors.AsType[*migrate.DirtyError](err); !ok || de.Version != 1 || n != 0 {
				t.Errorf("%s = %d, %v; want 0 and a *DirtyError at 1", name, n, err)
			} else if strings.Count(err.Error(), "migrate:") != 1 {
				t.Errorf("%s = %q, want one migrate: prefix", name, err)
			}
			if sqliteObject(t, db, c.kept) != c.want {
				t.Errorf("the step ran on a dirty ledger")
			}
			wantVersion(t, migrate.New(other), 1, true)
		})
	}
}

// TestMigrateUnreadableDirtyFlag: a ledger whose dirty flag is no boolean stops
// the run, and Force repairs it.
func TestMigrateUnreadableDirtyFlag(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	mustExec(t, db, "CREATE TABLE schema_migrations (version INTEGER NOT NULL, dirty TEXT)",
		"INSERT INTO schema_migrations (version, dirty) VALUES (1, 'half')")
	migs := []migrate.Migration{
		{Version: 1, Name: "a", Up: "CREATE TABLE a (x INTEGER)", Down: "DROP TABLE a"},
		{Version: 2, Name: "b", Up: "CREATE TABLE b (x INTEGER)", Down: "DROP TABLE b"},
	}
	m := migrate.New(db)
	if n, err := m.Up(ctx, migs); err == nil || n != 0 || !strings.Contains(err.Error(), `"half"`) {
		t.Fatalf("Up = %d, %v; want 0 and an error quoting the flag", n, err)
	}
	if sqliteObject(t, db, "b") {
		t.Fatal("a step ran on a ledger whose dirty flag is unreadable")
	}
	if err := m.Force(ctx, 1); err != nil {
		t.Fatalf("Force = %v", err)
	}
	if n, err := m.Up(ctx, migs); err != nil || n != 1 {
		t.Fatalf("Up after Force = %d, %v; want 1", n, err)
	}
	wantVersion(t, m, 2, false)
}

// TestMigrateNoTransactionOptOut: every opt-out form keeps the dirty-flag
// protocol for its step, so a failure leaves the step's earlier statements
// applied and the ledger dirty.
func TestMigrateNoTransactionOptOut(t *testing.T) {
	const body = "CREATE TABLE partial (x INTEGER);\nTHIS IS NOT SQL;\n"
	cases := map[string]fstest.MapFS{
		"liteorm":       {"000001_s.sql": {Data: []byte("-- liteorm:no-transaction\n" + body)}},
		"liteorm-split": {"000001_s.up.sql": {Data: []byte("-- liteorm:no-transaction\n" + body)}},
		"goose":         {"000001_s.sql": {Data: []byte("-- +goose NO TRANSACTION\n-- +goose Up\n" + body + "-- +goose Down\nDROP TABLE partial;")}},
		"sql-migrate":   {"000001_s.sql": {Data: []byte("-- +migrate Up notransaction\n" + body + "-- +migrate Down\nDROP TABLE partial;")}},
		"go":            nil,
	}
	for name, fsys := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db := openSQLite(t)
			migs := []migrate.Migration{{Version: 1, Name: "s", Up: body, UpNoTx: true}}
			if fsys != nil {
				var err error
				if migs, err = migrate.Load(fsys); err != nil {
					t.Fatal(err)
				}
			}
			m := migrate.New(db)
			if _, err := m.Up(ctx, migs); err == nil {
				t.Fatal("Up should fail")
			}
			wantVersion(t, m, 1, true)
			if !sqliteObject(t, db, "partial") {
				t.Error("a no-transaction step should leave its earlier statements applied")
			}
		})
	}
}

// TestMigrateConcurrentRunners: runners on separate pools against one fresh
// SQLite file serialize on the ledger; each version is applied exactly once and
// no runner sees a dirty ledger, a duplicate ledger table, or a busy error. It
// holds whether a transaction takes the write lock when it begins (the default)
// or at its first write (_txlock=deferred), where the order of the ledger write
// and the ledger read decides.
func TestMigrateConcurrentRunners(t *testing.T) {
	const (
		runners    = 4
		versions   = 8
		iterations = 10
		// The two ways to a busy error differ in how long they take. A runner
		// that queues for the write lock waits in SQLite for up to the busy
		// timeout; a runner that read the ledger before writing it fails at
		// once, whatever the timeout. So the runners get one attempt each, which
		// lets no wrong order through, and all the patience goes into the
		// timeout: an iteration's steps take well under a second in total, and a
		// minute leaves room for a host far slower than that.
		busyTimeout = time.Minute
	)
	// A deliberately slow step widens the window in which runners overlap.
	slow := "CREATE TABLE slow_%d AS WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 20000) SELECT x FROM c;\n"
	var migs []migrate.Migration
	for v := 1; v <= versions; v++ {
		up := fmt.Sprintf("INSERT INTO applied (v) VALUES (%d);\n", v) + fmt.Sprintf(slow, v)
		if v == 1 {
			up = "CREATE TABLE applied (v INTEGER NOT NULL);\n" + up
		}
		migs = append(migs, migrate.Migration{Version: uint64(v), Name: fmt.Sprint("v", v), Up: up})
	}

	for _, txlock := range []string{"immediate", "deferred"} {
		t.Run(txlock, func(t *testing.T) {
			for it := range iterations {
				dsn := fmt.Sprintf("file:%s?_txlock=%s&_pragma=busy_timeout(%d)",
					filepath.Join(t.TempDir(), fmt.Sprintf("race%d.db", it)), txlock, busyTimeout.Milliseconds())
				dbs := make([]*liteorm.DB, runners)
				for i := range dbs {
					db, err := sqlite.Open(t.Context(), dsn)
					if err != nil {
						t.Fatal(err)
					}
					dbs[i] = db
				}
				closeAll := func() {
					for _, db := range dbs {
						_ = db.Close()
					}
				}
				t.Cleanup(closeAll) // on an early failure; each iteration closes its own pools below
				var wg sync.WaitGroup
				start := make(chan struct{}) // release every runner at once so they overlap
				counts := make([]int, runners)
				errs := make([]error, runners)
				for i, db := range dbs {
					wg.Go(func() {
						<-start
						m := migrate.New(db, migrate.WithRetryPolicy(liteorm.RetryPolicy{MaxAttempts: 1}))
						counts[i], errs[i] = m.Up(context.Background(), slices.Clone(migs))
					})
				}
				close(start)
				wg.Wait()
				total := 0
				for i := range runners {
					if errs[i] != nil {
						t.Fatalf("iteration %d: runner %d: %v", it, i, errs[i])
					}
					total += counts[i]
				}
				if total != versions {
					t.Fatalf("iteration %d: runners applied %d steps in total, want %d", it, total, versions)
				}
				type row struct {
					N        int64 `db:"n"`
					Distinct int64 `db:"d"`
				}
				out, err := query.Raw[row](context.Background(), dbs[0], "SELECT count(*) AS n, count(DISTINCT v) AS d FROM applied")
				if err != nil {
					t.Fatal(err)
				}
				if out[0].N != versions || out[0].Distinct != versions {
					t.Fatalf("iteration %d: applied log has %d rows (%d distinct), want %d", it, out[0].N, out[0].Distinct, versions)
				}
				wantVersion(t, migrate.New(dbs[0]), versions, false)
				closeAll()
			}
		})
	}
}

// childRebuild is the standard SQLite table rebuild of a parent table referenced
// by an ON DELETE CASCADE foreign key. It relies on PRAGMA foreign_keys=OFF,
// which only takes effect outside a transaction.
const childRebuild = `PRAGMA foreign_keys=OFF;
CREATE TABLE parent_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT);
INSERT INTO parent_new (id, name) SELECT id, name FROM parent;
DROP TABLE parent;
ALTER TABLE parent_new RENAME TO parent;
PRAGMA foreign_key_check;
PRAGMA foreign_keys=ON;
`

func cascadeFixture(t *testing.T, db *liteorm.DB) {
	t.Helper()
	mustExec(t, db,
		"CREATE TABLE parent (id INTEGER PRIMARY KEY, name TEXT NOT NULL)",
		"CREATE TABLE child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL REFERENCES parent(id) ON DELETE CASCADE)",
		"INSERT INTO parent (id, name) VALUES (1, 'p')",
		"INSERT INTO child (id, parent_id) VALUES (1, 1), (2, 1)",
	)
}

func childRows(t *testing.T, db *liteorm.DB) int64 {
	t.Helper()
	type cnt struct {
		N int64 `db:"n"`
	}
	out, err := query.Raw[cnt](context.Background(), db, "SELECT count(*) AS n FROM child")
	if err != nil {
		t.Fatal(err)
	}
	return out[0].N
}

// TestMigrateRefusesForeignKeysPragmaInTransaction: a table rebuild that turns
// foreign keys off cannot work inside the step's transaction (the pragma is a
// no-op there, so dropping the parent cascades into the child). The runner
// refuses the step, naming the file and the directive, and changes nothing; the
// same file with the directive, run on one pinned connection, keeps the rows.
func TestMigrateRefusesForeignKeysPragmaInTransaction(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	cascadeFixture(t, db)

	migs, err := migrate.Load(fstest.MapFS{"000001_rebuild_parent.up.sql": {Data: []byte(childRebuild)}})
	if err != nil {
		t.Fatal(err)
	}
	m := migrate.New(db)
	_, err = m.Up(ctx, migs)
	if n := childRows(t, db); n != 2 {
		t.Fatalf("child rows = %d after the refused step, want 2 (Up err: %v)", n, err)
	}
	if err == nil || !strings.Contains(err.Error(), "000001_rebuild_parent.up.sql") || !strings.Contains(err.Error(), "-- liteorm:no-transaction") {
		t.Fatalf("Up = %v, want a refusal naming the file and the directive", err)
	}
	wantVersion(t, m, 0, false)

	// With the directive, on a single pinned connection, the rebuild keeps the rows.
	migs, err = migrate.Load(fstest.MapFS{"000001_rebuild_parent.up.sql": {Data: []byte("-- liteorm:no-transaction\n" + childRebuild)}})
	if err != nil {
		t.Fatal(err)
	}
	pinned, _, release, err := sqlite.PinNative(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	if n, err := migrate.New(pinned).Up(ctx, migs); err != nil || n != 1 {
		t.Fatalf("Up with the directive = %d, %v; want 1", n, err)
	}
	if n := childRows(t, db); n != 2 {
		t.Fatalf("child rows = %d after the rebuild, want 2", n)
	}
}

// TestMigrateRefusesTransactionControl: a step that issues its own transaction
// control is refused before anything runs, for files and for Go-built steps.
func TestMigrateRefusesTransactionControl(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"begin":    "BEGIN; CREATE TABLE x (a INTEGER); COMMIT;",
		"begin-tx": "BEGIN IMMEDIATE TRANSACTION; CREATE TABLE x (a INTEGER); END TRANSACTION;",
		"commit":   "CREATE TABLE x (a INTEGER); COMMIT;",
		"rollback": "CREATE TABLE x (a INTEGER); ROLLBACK;",
		"pragma":   "PRAGMA main.foreign_keys = 0; CREATE TABLE x (a INTEGER);",
	} {
		t.Run(name, func(t *testing.T) {
			db := openSQLite(t)
			file := "000003_" + strings.ReplaceAll(name, "-", "_") + ".sql"
			migs, err := migrate.Load(fstest.MapFS{file: {Data: []byte(body)}})
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(db)
			if _, err := m.Up(ctx, migs); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "-- liteorm:no-transaction") {
				t.Fatalf("Up = %v, want a refusal naming %s and the directive", err, file)
			}
			if sqliteObject(t, db, "x") {
				t.Error("a refused step must not run")
			}
			wantVersion(t, m, 0, false)
		})
	}
	// A Go-built step is named by version and name and points at its flag.
	db := openSQLite(t)
	_, err := migrate.New(db).Up(ctx, []migrate.Migration{{Version: 4, Name: "rebuild", Up: childRebuild}})
	if err == nil || !strings.Contains(err.Error(), `4 "rebuild"`) || !strings.Contains(err.Error(), "UpNoTx") {
		t.Fatalf("Up = %v, want a refusal naming the migration and UpNoTx", err)
	}
	// Savepoints nest inside the step's transaction and are allowed.
	if n, err := migrate.New(db).Up(ctx, []migrate.Migration{{Version: 1, Name: "sp",
		Up: "SAVEPOINT s; CREATE TABLE y (a INTEGER); ROLLBACK TO s; RELEASE s; CREATE TABLE z (a INTEGER)"}}); err != nil || n != 1 {
		t.Fatalf("savepoint step = %d, %v; want 1", n, err)
	}
	if sqliteObject(t, db, "y") || !sqliteObject(t, db, "z") {
		t.Error("savepoint step applied the wrong statements")
	}
}

// TestMigrateWaitsOutSlowStep: a runner that waits on another runner's slow
// step for longer than SQLite's busy timeout retries the step instead of
// failing; each version is still applied exactly once.
func TestMigrateWaitsOutSlowStep(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "slow.db")
	// Each runner gets its own pool, pinned to one connection with a short busy
	// timeout so the wait outlasts it.
	runner := func() *liteorm.DB {
		db, err := sqlite.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		pinned, _, release, err := sqlite.PinNative(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = release() })
		mustExec(t, pinned, "PRAGMA busy_timeout = 20")
		return pinned
	}
	dbs := []*liteorm.DB{runner(), runner()}
	slow := "CREATE TABLE slow_%d AS WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 400000) SELECT x FROM c;\n"
	migs := []migrate.Migration{
		{Version: 1, Name: "log", Up: "CREATE TABLE applied (v INTEGER NOT NULL)"},
		{Version: 2, Name: "slow2", Up: "INSERT INTO applied (v) VALUES (2);\n" + fmt.Sprintf(slow, 2)},
		{Version: 3, Name: "slow3", Up: "INSERT INTO applied (v) VALUES (3);\n" + fmt.Sprintf(slow, 3)},
	}
	// The waiting runner makes one attempt per busy timeout and backoff, so its
	// patience is Max times at most a quarter of a second: over four minutes,
	// against slow steps that take under a second on an idle host. The default
	// 50 attempts last about twelve seconds, which a starved host can outrun.
	retry := migrate.WithRetryPolicy(liteorm.RetryPolicy{
		MaxAttempts: 1000,
		Backoff: func(attempt int) time.Duration {
			return min(time.Duration(attempt)*10*time.Millisecond, 250*time.Millisecond)
		},
	})
	// Create the ledger first so both runners contend on the slow steps.
	if _, err := migrate.New(dbs[0]).UpTo(ctx, migs, 1); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	counts := make([]int, len(dbs))
	errs := make([]error, len(dbs))
	for i, db := range dbs {
		wg.Go(func() {
			<-start
			counts[i], errs[i] = migrate.New(db, retry).Up(ctx, slices.Clone(migs))
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("runner %d: %v", i, err)
		}
	}
	if counts[0]+counts[1] != 2 {
		t.Fatalf("runners applied %d steps, want 2", counts[0]+counts[1])
	}
	type row struct {
		N int64 `db:"n"`
	}
	out, err := query.Raw[row](ctx, dbs[0], "SELECT count(*) AS n FROM applied")
	if err != nil || out[0].N != 2 {
		t.Fatalf("applied log = %+v, %v; want 2 rows", out, err)
	}
}

// TestMigrateSeedsEmptyLedger: a ledger table left without its row (a crash
// between creating and seeding it) is seeded on the next run.
func TestMigrateSeedsEmptyLedger(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	mustExec(t, db, "CREATE TABLE schema_migrations (version INTEGER NOT NULL, dirty BOOLEAN NOT NULL)")
	m := migrate.New(db)
	if n, err := m.Up(ctx, []migrate.Migration{{Version: 1, Name: "a", Up: "CREATE TABLE a (x INTEGER)"}}); err != nil || n != 1 {
		t.Fatalf("Up = %d, %v; want 1", n, err)
	}
	wantVersion(t, m, 1, false)
	type row struct {
		N int64 `db:"n"`
	}
	if out, err := query.Raw[row](ctx, db, "SELECT count(*) AS n FROM schema_migrations"); err != nil || out[0].N != 1 {
		t.Fatalf("ledger rows = %+v, %v; want 1", out, err)
	}
	// Force on an empty ledger records the version too.
	db2 := openSQLite(t)
	mustExec(t, db2, "CREATE TABLE schema_migrations (version INTEGER NOT NULL, dirty BOOLEAN NOT NULL)")
	m2 := migrate.New(db2)
	if err := m2.Force(ctx, 7); err != nil {
		t.Fatal(err)
	}
	wantVersion(t, m2, 7, false)
}

// TestMigrateCallerOwnedTxRefusesNoTxStep: a no-transaction step cannot be
// honored inside a caller's transaction, so the run is refused before any step.
func TestMigrateCallerOwnedTxRefusesNoTxStep(t *testing.T) {
	ctx := context.Background()
	db := openSQLite(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	migs := []migrate.Migration{
		{Version: 1, Name: "a", Up: "CREATE TABLE a (x INTEGER)"},
		{Version: 2, Name: "idx", Up: "CREATE INDEX ia ON a (x)", UpNoTx: true},
	}
	n, err := migrate.New(tx).Up(ctx, migs)
	if err == nil || n != 0 || !strings.Contains(err.Error(), `2 "idx"`) {
		t.Fatalf("Up in caller tx = %d, %v; want 0 and an error naming the no-transaction step", n, err)
	}
	// Down refuses the same way.
	if _, err := migrate.New(tx).UpTo(ctx, migs, 1); err != nil {
		t.Fatal(err)
	}
	migs[0].DownNoTx, migs[0].Down = true, "DROP TABLE a"
	if _, err := migrate.New(tx).Rollback(ctx, migs); err == nil || !strings.Contains(err.Error(), `1 "a"`) {
		t.Fatalf("Rollback in caller tx = %v; want an error naming the no-transaction step", err)
	}
}

// TestMigrateNoTxStepRunsOnOneConnection: a no-transaction table rebuild on a
// plain pooled handle runs every statement on one connection, so turning
// foreign keys off reaches the DROP TABLE and the child rows survive while
// other goroutines keep the pool busy.
func TestMigrateNoTxStepRunsOnOneConnection(t *testing.T) {
	ctx := context.Background()
	migs, err := migrate.Load(fstest.MapFS{"000001_rebuild_parent.up.sql": {Data: []byte("-- liteorm:no-transaction\n" + childRebuild)}})
	if err != nil {
		t.Fatal(err)
	}
	for it := range 40 {
		db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), fmt.Sprintf("pool%d.db", it)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		cascadeFixture(t, db)

		stop := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					if rows, err := db.Query(ctx, "SELECT 1"); err == nil {
						for rows.Next() {
						}
						_ = rows.Close()
					}
				}
			})
		}
		n, err := migrate.New(db).Up(ctx, migs)
		close(stop)
		wg.Wait()
		if err != nil || n != 1 {
			t.Fatalf("iteration %d: Up = %d, %v; want 1", it, n, err)
		}
		if c := childRows(t, db); c != 2 {
			t.Fatalf("iteration %d: child rows = %d after the rebuild, want 2", it, c)
		}
		_ = db.Close()
	}
}

// unpinnable hides every optional capability of a backend except transactions,
// standing in for a backend that cannot pin a connection.
type unpinnable struct {
	liteorm.Querier
	liteorm.Beginner
}

// TestMigrateNoTxStepNeedsOneConnection: on a backend that cannot pin a
// connection, a no-transaction step with a connection-scoped statement is
// refused rather than run across pooled connections; other no-transaction
// steps still run.
func TestMigrateNoTxStepNeedsOneConnection(t *testing.T) {
	ctx := context.Background()
	base := openSQLite(t)
	q := base.Querier()
	db := liteorm.New(unpinnable{Querier: q, Beginner: q.(liteorm.Beginner)}, base.Dialect())
	cascadeFixture(t, db)

	migs, err := migrate.Load(fstest.MapFS{"000001_rebuild_parent.up.sql": {Data: []byte("-- liteorm:no-transaction\n" + childRebuild)}})
	if err != nil {
		t.Fatal(err)
	}
	m := migrate.New(db)
	if _, err := m.Up(ctx, migs); err == nil || !strings.Contains(err.Error(), "000001_rebuild_parent.up.sql") || !strings.Contains(err.Error(), "single connection") {
		t.Fatalf("Up = %v, want a refusal naming the file and the single-connection requirement", err)
	} else if !errors.Is(err, liteorm.ErrUnsupported) {
		t.Fatalf("Up = %v, want it to match liteorm.ErrUnsupported", err)
	}
	if c := childRows(t, db); c != 2 {
		t.Fatalf("child rows = %d, want 2", c)
	}
	wantVersion(t, m, 0, false)

	plain := []migrate.Migration{{Version: 1, Name: "idx", Up: "CREATE INDEX child_parent ON child (parent_id)", UpNoTx: true}}
	if n, err := m.Up(ctx, plain); err != nil || n != 1 {
		t.Fatalf("Up of a pool-safe no-transaction step = %d, %v; want 1", n, err)
	}
}

// TestMigrateTriggerSteps: a trigger's BEGIN … END body is one statement, so a
// step creating one applies inside the step's transaction with no refusal,
// whether it comes from a split file, a goose file marking the statement with
// StatementBegin/StatementEnd (with a body only those markers keep whole), or
// Go.
func TestMigrateTriggerSteps(t *testing.T) {
	const tables = "CREATE TABLE t (a INTEGER);\nCREATE TABLE audit (a INTEGER, kind TEXT);\n"
	const trigger = `CREATE TRIGGER t_ai AFTER INSERT ON t BEGIN
  INSERT INTO audit (a, kind) VALUES (NEW.a, CASE WHEN NEW.a > 0 THEN 'pos' ELSE 'neg' END);
  INSERT INTO audit (a, kind) VALUES (NEW.a, 'second');
END;
`
	load := func(name, body string) []migrate.Migration {
		migs, err := migrate.Load(fstest.MapFS{name: {Data: []byte(body)}})
		if err != nil {
			t.Fatal(err)
		}
		return migs
	}
	// A body the splitter alone would cut: the column named end looks like the
	// END closing the body, so only the StatementBegin/StatementEnd markers
	// keep it whole.
	const endColumn = `CREATE TRIGGER t_ai AFTER INSERT ON t BEGIN
  INSERT INTO audit (a, kind, end) VALUES (NEW.a, 'first', 1);
  INSERT INTO audit (a, kind) VALUES (NEW.a, 'second');
END;
`
	cases := map[string][]migrate.Migration{
		"split": load("000001_trigger.up.sql", tables+trigger),
		"goose": load("000001_trigger.sql", "-- +goose Up\n"+tables+"ALTER TABLE audit ADD COLUMN end INTEGER;\n"+
			"-- +goose StatementBegin\n"+endColumn+"-- +goose StatementEnd\n"+
			"-- +goose Down\nDROP TRIGGER t_ai;\n"),
		"go": {{Version: 1, Name: "trigger", Up: tables + trigger}},
	}
	for name, migs := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db := openSQLite(t)
			m := migrate.New(db)
			if n, err := m.Up(ctx, migs); err != nil || n != 1 {
				t.Fatalf("Up = %d, %v; want 1", n, err)
			}
			wantVersion(t, m, 1, false)
			mustExec(t, db, "INSERT INTO t (a) VALUES (1)")
			type row struct {
				N int64 `db:"n"`
			}
			out, err := query.Raw[row](ctx, db, "SELECT count(*) AS n FROM audit")
			if err != nil || out[0].N != 2 {
				t.Fatalf("audit rows = %+v, %v; want 2 (the whole trigger body)", out, err)
			}
		})
	}
}

// TestMigrateRefusesUnsafeStatementBlock: a goose StatementBegin/StatementEnd
// block runs verbatim as one statement, but the refusal checks still look at
// every statement inside it, so a table rebuild that turns foreign keys off, or
// a block carrying its own BEGIN … COMMIT, is refused rather than run inside
// the step's transaction.
func TestMigrateRefusesUnsafeStatementBlock(t *testing.T) {
	ctx := context.Background()
	block := func(body string) string {
		return "-- +goose Up\n-- +goose StatementBegin\n-- the whole step as one statement\n" + body +
			"\n-- +goose StatementEnd\n-- +goose Down\nSELECT 1;\n"
	}
	for name, body := range map[string]string{
		"rebuild":      block(childRebuild),
		"begin-commit": block("BEGIN;\nCREATE TABLE x (a INTEGER);\nCOMMIT;"),
		// The rebuild comes after a trigger, whose body ends the transaction
		// checks but not the PRAGMA foreign_keys check.
		"trigger-then-rebuild": block("CREATE TRIGGER t_ai AFTER INSERT ON child BEGIN SELECT 1; END;\n" + childRebuild),
	} {
		t.Run(name, func(t *testing.T) {
			db := openSQLite(t)
			cascadeFixture(t, db)
			file := "000001_" + strings.ReplaceAll(name, "-", "_") + ".sql"
			migs, err := migrate.Load(fstest.MapFS{file: {Data: []byte(body)}})
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(db)
			_, err = m.Up(ctx, migs)
			if n := childRows(t, db); n != 2 {
				t.Fatalf("child rows = %d after the refused step, want 2 (Up err: %v)", n, err)
			}
			if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "-- liteorm:no-transaction") {
				t.Fatalf("Up = %v, want a refusal naming %s and the directive", err, file)
			}
			if sqliteObject(t, db, "x") {
				t.Error("a refused step must not run")
			}
			wantVersion(t, m, 0, false)
		})
	}
}

// TestMigrateRefusesRebuildAfterMisreadTrigger: SQLite accepts begin as a
// column name, so a trigger body using it never closes for the splitter and
// the rebuild after it is merged into the trigger statement. The PRAGMA
// foreign_keys check does not depend on that reading, so the step is still
// refused, as a plain file and inside a statement block.
func TestMigrateRefusesRebuildAfterMisreadTrigger(t *testing.T) {
	ctx := context.Background()
	const step = "ALTER TABLE child ADD COLUMN begin INT;\n" +
		"CREATE TRIGGER t_ai AFTER INSERT ON child BEGIN UPDATE child SET begin = 1 WHERE id = new.id; END;\n" + childRebuild
	for name, body := range map[string]string{
		"plain": "-- +goose Up\n" + step + "-- +goose Down\nSELECT 1;\n",
		"block": "-- +goose Up\n-- +goose StatementBegin\n" + step + "-- +goose StatementEnd\n-- +goose Down\nSELECT 1;\n",
	} {
		t.Run(name, func(t *testing.T) {
			db := openSQLite(t)
			cascadeFixture(t, db)
			file := "000001_" + name + ".sql"
			migs, err := migrate.Load(fstest.MapFS{file: {Data: []byte(body)}})
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(db)
			_, err = m.Up(ctx, migs)
			if n := childRows(t, db); n != 2 {
				t.Fatalf("child rows = %d after the refused step, want 2 (Up err: %v)", n, err)
			}
			if err == nil || !strings.Contains(err.Error(), "PRAGMA foreign_keys") || !strings.Contains(err.Error(), file) {
				t.Fatalf("Up = %v, want a PRAGMA foreign_keys refusal naming %s", err, file)
			}
			wantVersion(t, m, 0, false)
		})
	}
}
