package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/fstest"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// TestMigrateRunnerLifecycle exercises the runner methods the suite previously
// left untested: Up/UpTo/Down/DownTo/Version/Status and the dirty-ledger refusal.
func TestMigrateRunnerLifecycle(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "mig.db"))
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

	if err := m.Down(ctx, migs); err != nil { // one step: 3 -> 2
		t.Fatal(err)
	}
	mustVersion(2)

	if err := m.DownTo(ctx, migs, 0); err != nil { // all the way down
		t.Fatal(err)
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
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "mig.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustExec(t *testing.T, sess liteorm.Session, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := sess.ExecContext(context.Background(), s); err != nil {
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
	if err := m.Down(ctx, migs); err == nil {
		t.Fatal("a broken down step should fail")
	}
	wantVersion(t, m, 1, false)
	if !sqliteObject(t, db, "ia") {
		t.Fatal("ia was dropped by a down step that rolled back")
	}

	// The same down step opted out of the transaction keeps the dirty protocol.
	migs[0].DownNoTx = true
	if err := m.Down(ctx, migs); err == nil {
		t.Fatal("a broken down step should fail")
	}
	wantVersion(t, m, 1, true)
	if sqliteObject(t, db, "ia") {
		t.Error("a no-transaction down step should leave its earlier statements applied")
	}
}

// TestMigrateCallerOwnedTx: a Migrator on a *liteorm.BoundTx runs inline and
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
// SQLite file serialise on the ledger; each version is applied exactly once and
// no runner sees a dirty ledger, a duplicate ledger table, or a busy error.
func TestMigrateConcurrentRunners(t *testing.T) {
	const (
		runners    = 4
		versions   = 8
		iterations = 20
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

	for it := range iterations {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("race%d.db", it))
		dbs := make([]*liteorm.DB, runners)
		for i := range dbs {
			db, err := sqlite.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			dbs[i] = db
		}
		var wg sync.WaitGroup
		start := make(chan struct{}) // release every runner at once so they overlap
		counts := make([]int, runners)
		errs := make([]error, runners)
		for i, db := range dbs {
			wg.Go(func() {
				<-start
				counts[i], errs[i] = migrate.New(db).Up(context.Background(), slices.Clone(migs))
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
	}
}
