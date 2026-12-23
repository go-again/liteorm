package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// apParentFresh / apChildFresh are what a new build creates when it runs before
// declaring the previous names: empty tables under the current names, the child
// holding a foreign key to the parent.
type apParentFresh struct {
	ID   int64
	Name string
}

func (apParentFresh) TableName() string { return "ap_parents" }

type apChildFresh struct {
	ID       int64
	Name     string
	ParentID int64          `orm:"parent_id"`
	Parent   *apParentFresh `orm:"fk:parent_id,constraint:fk"`
}

func (apChildFresh) TableName() string { return "ap_children" }

// statementHook is an observer that runs fn before every statement and executes
// the statement under the context fn returns.
type statementHook func(ctx context.Context, ev *liteorm.QueryEvent) context.Context

func (h statementHook) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	return h(ctx, ev)
}
func (statementHook) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// seedFreshRun leaves the state after an old build wrote data and a new build
// then ran once without declaring the previous names: old parent and child with
// rows, plus empty current parent and child linked by a foreign key.
func seedFreshRun(t *testing.T, db *liteorm.DB) (parentID int64) {
	t.Helper()
	ctx := context.Background()
	dropTables(t, db, apTables...)
	t.Cleanup(func() { dropTables(t, db, apTables...) })
	if err := orm.AutoMigrate[apParentOld](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[apChildOld](ctx, db); err != nil {
		t.Fatal(err)
	}
	p := apParentOld{Name: "p1"}
	if err := orm.NewRepo[apParentOld](db).Create(ctx, &p); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[apChildOld](db).Create(ctx, &apChildOld{Name: "c1", ParentID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{apParentFresh{}, apChildFresh{}}); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// adoptAfterFreshRunScenario adopts over empty current tables that reference each
// other: the empty child must be dropped before the empty parent it points at.
func adoptAfterFreshRunScenario(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	pid := seedFreshRun(t, db)
	if err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, apChild{}}); err != nil {
		t.Fatalf("AutoMigrateAll over empty current tables: %v", err)
	}
	assertTables(t, db, map[string]bool{"ap_parents": true, "ap_children": true, "ap_old_parents": false, "ap_old_children": false})
	if got, err := orm.NewRepo[apParent](db).Get(ctx, pid); err != nil || got.Name != "p1" {
		t.Fatalf("adopted parent = %+v, %v", got, err)
	}
	if n := countRows(t, db, "ap_children"); n != 1 {
		t.Fatalf("adopted children = %d rows, want 1", n)
	}
	fks, err := orm.IntrospectForeignKeys(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(fks["ap_children"], func(fk orm.ForeignKey) bool {
		return fk.FromColumn == "parent_id" && fk.RefTable == "ap_parents"
	}) {
		t.Fatalf("ap_children foreign keys = %+v, want parent_id -> ap_parents", fks["ap_children"])
	}
}

func TestAdoptAfterFreshRunSQLite(t *testing.T) {
	var drops []string
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "fresh.db"), liteorm.WithObserver(statementHook(
		func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
			if strings.HasPrefix(ev.SQL, "DROP TABLE \"") {
				drops = append(drops, ev.SQL)
			}
			return ctx
		})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptAfterFreshRunScenario(t, db)
	// Ignore the scenario's own setup/cleanup drops (DROP TABLE IF EXISTS).
	want := []string{`DROP TABLE "ap_children"`, `DROP TABLE "ap_parents"`}
	if !slices.Equal(drops, want) {
		t.Fatalf("drops = %q, want the referencing table first: %q", drops, want)
	}
}

func TestAdoptAfterFreshRunPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres adoption scenario")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptAfterFreshRunScenario(t, db)
}

func TestAdoptAfterFreshRunMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL adoption scenario")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptAfterFreshRunScenario(t, db)
}

func TestAdoptAfterFreshRunMariaDB(t *testing.T) {
	adoptAfterFreshRunScenario(t, openMariaDB(t))
}

func TestAdoptAfterFreshRunMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the MSSQL adoption scenario")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptAfterFreshRunScenario(t, db)
}

// TestAdoptRollsBackAsOneUnit fails the last rename of an AutoMigrateAll apply
// phase and checks that every earlier drop and rename was rolled back with it.
func TestAdoptRollsBackAsOneUnit(t *testing.T) {
	ctx := context.Background()
	failRename := false
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "rollback.db"), liteorm.WithObserver(statementHook(
		func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
			if failRename && strings.HasPrefix(ev.SQL, `ALTER TABLE "ap_old_children" RENAME`) {
				cctx, cancel := context.WithCancel(ctx)
				cancel()
				return cctx
			}
			return ctx
		})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	seedFreshRun(t, db)

	failRename = true
	if err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, apChild{}}); err == nil {
		t.Fatal("AutoMigrateAll with a failing rename: want an error")
	}
	failRename = false
	assertTables(t, db, map[string]bool{"ap_parents": true, "ap_children": true, "ap_old_parents": true, "ap_old_children": true})
	if countRows(t, db, "ap_old_parents") != 1 || countRows(t, db, "ap_old_children") != 1 {
		t.Fatal("old tables lost rows")
	}
	// The rolled-back state is the starting state, so a clean re-run adopts.
	if err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, apChild{}}); err != nil {
		t.Fatal(err)
	}
	assertTables(t, db, map[string]bool{"ap_old_parents": false, "ap_old_children": false})
}

// TestAdoptConcurrentAdopter lets another process complete the same adoption — and
// write to the adopted table — between this process's plan and its first change.
// This process must notice under its lock that nothing is left to do, rather than
// act on its stale plan and drop the freshly adopted table.
func TestAdoptConcurrentAdopter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "race.db")
	other, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if err := orm.AutoMigrate[adItemV1](ctx, other); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if err := orm.NewRepo[adItemV1](other).Create(ctx, &adItemV1{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrate[adItem](ctx, other); err != nil { // an earlier run left it empty
		t.Fatal(err)
	}
	prev := orm.WithPreviousTableNames("ad_old_items")

	raced := false
	db := openDeferred(t, path, liteorm.WithObserver(statementHook(
		func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
			if !raced && ev.Op == liteorm.OpExec {
				raced = true
				if err := orm.AutoMigrate[adItem](ctx, other, prev); err != nil {
					t.Errorf("other process: %v", err)
				}
				if err := orm.NewRepo[adItem](other).Create(ctx, &adItem{Name: "after"}); err != nil {
					t.Errorf("other process write: %v", err)
				}
			}
			return ctx
		})))

	if err := orm.AutoMigrate[adItem](ctx, db, prev); err != nil {
		t.Fatalf("second adopter: %v", err)
	}
	if !raced {
		t.Fatal("the adoption ran no statement to race with")
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
	if n := countRows(t, db, "ad_items"); n != 3 {
		t.Fatalf("ad_items = %d rows, want the 2 adopted + 1 written after", n)
	}
}

// TestAdoptIgnoresOtherSchemaPostgres puts a table named like the previous table
// in a schema other than the current one: it is not the model's previous table,
// so adoption must neither rename nor drop it.
func TestAdoptIgnoresOtherSchemaPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres schema-scope scenario")
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	reset := func() {
		dropTables(t, db, "ad_items", "ad_old_items")
		if _, err := db.ExecContext(ctx, "DROP SCHEMA IF EXISTS ad_other CASCADE"); err != nil {
			t.Fatal(err)
		}
	}
	reset()
	t.Cleanup(reset)
	for _, q := range []string{
		"CREATE SCHEMA ad_other",
		"CREATE TABLE ad_other.ad_old_items (id BIGINT PRIMARY KEY, name TEXT)",
		"INSERT INTO ad_other.ad_old_items VALUES (1, 'elsewhere')",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items")); err != nil {
		t.Fatalf("a same-named table in another schema must be ignored: %v", err)
	}
	assertTables(t, db, map[string]bool{"ad_items": true})
	if n := countRows(t, db, "ad_other.ad_old_items"); n != 1 {
		t.Fatalf("ad_other.ad_old_items = %d rows, want 1", n)
	}
}
