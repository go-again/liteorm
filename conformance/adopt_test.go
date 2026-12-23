package conformance_test

import (
	"context"
	"errors"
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

// Adoption models: the "old" pair is what an earlier build created; the current
// pair declares the old names via PreviousTableNames. The child holds a foreign
// key to the parent, so adopting both proves the reference follows the rename.
type apParentOld struct {
	ID   int64
	Name string
}

func (apParentOld) TableName() string { return "ap_old_parents" }

type apChildOld struct {
	ID       int64
	Name     string
	ParentID int64        `orm:"parent_id"`
	Parent   *apParentOld `orm:"fk:parent_id,constraint:fk"`
}

func (apChildOld) TableName() string { return "ap_old_children" }

type apParent struct {
	ID   int64
	Name string
}

func (apParent) TableName() string            { return "ap_parents" }
func (apParent) PreviousTableNames() []string { return []string{"ap_old_parents"} }

type apChild struct {
	ID       int64
	Name     string
	ParentID int64     `orm:"parent_id"`
	Parent   *apParent `orm:"fk:parent_id,constraint:fk"`
}

func (apChild) TableName() string            { return "ap_children" }
func (apChild) PreviousTableNames() []string { return []string{"ap_old_children"} }

var apTables = []string{"ap_children", "ap_old_children", "ap_parents", "ap_old_parents"}

func TestAdoptPreviousTableSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "adopt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptScenario(t, db)
}

func TestAdoptPreviousTablePostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres adoption scenario")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptScenario(t, db)
}

func TestAdoptPreviousTableMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL adoption scenario")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptScenario(t, db)
}

func TestAdoptPreviousTableMariaDB(t *testing.T) {
	adoptScenario(t, openMariaDB(t))
}

func TestAdoptPreviousTableMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the MSSQL adoption scenario")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptScenario(t, db)
}

// adoptScenario renames two related tables with data on one backend: rows, ids,
// the autoincrement sequence and the child's foreign key all carry over, and a
// second run is a no-op.
func adoptScenario(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	dropTables(t, db, apTables...)
	t.Cleanup(func() { dropTables(t, db, apTables...) })

	if err := orm.AutoMigrate[apParentOld](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[apChildOld](ctx, db); err != nil {
		t.Fatal(err)
	}
	parents := orm.NewRepo[apParentOld](db)
	p1, p2 := apParentOld{Name: "p1"}, apParentOld{Name: "p2"}
	for _, p := range []*apParentOld{&p1, &p2} {
		if err := parents.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.NewRepo[apChildOld](db).Create(ctx, &apChildOld{Name: "c1", ParentID: p1.ID}); err != nil {
		t.Fatal(err)
	}
	// Delete the newest parent so the sequence is ahead of MAX(id): a fresh table
	// (or a lost sequence) would hand out p2's id again.
	if err := parents.Delete(ctx, &p2); err != nil {
		t.Fatal(err)
	}

	if err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, apChild{}}); err != nil {
		t.Fatalf("AutoMigrateAll adopting both tables: %v", err)
	}
	assertTables(t, db, map[string]bool{"ap_parents": true, "ap_children": true, "ap_old_parents": false, "ap_old_children": false})

	got, err := orm.NewRepo[apParent](db).Get(ctx, p1.ID)
	if err != nil || got.Name != "p1" {
		t.Fatalf("adopted parent p1 = %+v, %v", got, err)
	}
	if n := countRows(t, db, "ap_children"); n != 1 {
		t.Fatalf("adopted children = %d rows, want 1", n)
	}

	// The child's foreign key now targets the parent's new name …
	fks, err := orm.IntrospectForeignKeys(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(fks["ap_children"], func(fk orm.ForeignKey) bool {
		return fk.FromColumn == "parent_id" && fk.RefTable == "ap_parents"
	}) {
		t.Fatalf("ap_children foreign keys = %+v, want parent_id -> ap_parents", fks["ap_children"])
	}
	// … and is still enforced.
	children := orm.NewRepo[apChild](db)
	if err := children.Create(ctx, &apChild{Name: "orphan", ParentID: 999999}); !errors.Is(err, liteorm.ErrForeignKey) {
		t.Fatalf("orphan child insert: err = %v, want ErrForeignKey", err)
	}

	// Inserts continue from the old sequence, not from MAX(id)+1.
	p3 := apParent{Name: "p3"}
	if err := orm.NewRepo[apParent](db).Create(ctx, &p3); err != nil {
		t.Fatal(err)
	}
	if p3.ID <= p2.ID {
		t.Fatalf("new parent id = %d, want > %d (the deleted row's id)", p3.ID, p2.ID)
	}
	if err := children.Create(ctx, &apChild{Name: "c2", ParentID: p3.ID}); err != nil {
		t.Fatal(err)
	}

	// Once adopted, the previous name is gone and re-running is a no-op.
	if err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, apChild{}}); err != nil {
		t.Fatalf("second AutoMigrateAll: %v", err)
	}
	if n := countRows(t, db, "ap_parents"); n != 2 {
		t.Fatalf("ap_parents after re-run = %d rows, want 2", n)
	}

	// Both tables holding rows is never resolved silently.
	if err := orm.AutoMigrate[apParentOld](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[apParentOld](db).Create(ctx, &apParentOld{Name: "stray"}); err != nil {
		t.Fatal(err)
	}
	err = orm.AutoMigrate[apParent](ctx, db)
	if err == nil || !strings.Contains(err.Error(), "ap_old_parents") || !strings.Contains(err.Error(), "ap_parents") {
		t.Fatalf("both tables with rows: err = %v, want an error naming both", err)
	}
	if countRows(t, db, "ap_parents") != 2 || countRows(t, db, "ap_old_parents") != 1 {
		t.Fatal("a refused adoption touched a table")
	}
}

// --- SQLite: every row of the adoption rules, and the refusals ---

type adItemV1 struct {
	ID   int64
	Name string
}

func (adItemV1) TableName() string { return "ad_old_items" }

type adItemV0 struct {
	ID   int64
	Name string
}

func (adItemV0) TableName() string { return "ad_older_items" }

// adItem declares its previous names only through the per-call option.
type adItem struct {
	ID   int64
	Name string
}

func (adItem) TableName() string { return "ad_items" }

// adItemM declares one previous name by method; the option adds another.
type adItemM struct {
	ID   int64
	Name string
}

func (adItemM) TableName() string            { return "ad_items" }
func (adItemM) PreviousTableNames() []string { return []string{"ad_old_items", "ad_items"} }

type adDoc struct {
	ID   int64
	Body string `fts:""`
}

func (adDoc) TableName() string            { return "ad_docs" }
func (adDoc) PreviousTableNames() []string { return []string{"ad_old_docs"} }

type adDocOld struct {
	ID   int64
	Body string `fts:""`
}

func (adDocOld) TableName() string { return "ad_old_docs" }

type adOwner struct {
	ID   int64
	Name string
	Toys []adToy `orm:"polymorphic:Owner"`
}

func (adOwner) TableName() string            { return "ad_owners" }
func (adOwner) PreviousTableNames() []string { return []string{"ad_old_owners"} }

type adOwnerPinned struct {
	ID   int64
	Name string
	Toys []adToy `orm:"polymorphic:Owner,polymorphicValue:ad_old_owners"`
}

func (adOwnerPinned) TableName() string            { return "ad_owners" }
func (adOwnerPinned) PreviousTableNames() []string { return []string{"ad_old_owners"} }

type adToy struct {
	ID        int64
	Name      string
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type"`
}

func (adToy) TableName() string { return "ad_toys" }

// adClaimA and adClaimB both claim the same previous table.
type adClaimA struct{ ID int64 }

func (adClaimA) TableName() string            { return "ad_claim_a" }
func (adClaimA) PreviousTableNames() []string { return []string{"ad_old_items"} }

type adClaimB struct{ ID int64 }

func (adClaimB) TableName() string            { return "ad_claim_b" }
func (adClaimB) PreviousTableNames() []string { return []string{"ad_old_items"} }

func TestAdoptPreviousTableRules(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) *liteorm.DB {
		t.Helper()
		db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "adopt.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	seed := func(t *testing.T, db *liteorm.DB, names ...string) {
		t.Helper()
		if err := orm.AutoMigrate[adItemV1](ctx, db); err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if err := orm.NewRepo[adItemV1](db).Create(ctx, &adItemV1{Name: n}); err != nil {
				t.Fatal(err)
			}
		}
	}
	prev := orm.WithPreviousTableNames("ad_old_items")

	t.Run("PreviousAbsent", func(t *testing.T) {
		db := open(t)
		if err := orm.AutoMigrate[adItem](ctx, db, prev); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
	})

	t.Run("CurrentAbsent", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a", "b")
		if err := orm.AutoMigrate[adItem](ctx, db, prev); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
		got, err := orm.NewRepo[adItem](db).Get(ctx, 2)
		if err != nil || got.Name != "b" {
			t.Fatalf("adopted row 2 = %+v, %v", got, err)
		}
	})

	t.Run("CurrentEmpty", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItem](ctx, db); err != nil { // an earlier build created it empty
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[adItem](ctx, db, prev); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
		if n := countRows(t, db, "ad_items"); n != 1 {
			t.Fatalf("ad_items = %d rows, want the adopted 1", n)
		}
	})

	t.Run("CurrentHasRows", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItem](ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[adItem](db).Create(ctx, &adItem{Name: "new"}); err != nil {
			t.Fatal(err)
		}
		err := orm.AutoMigrate[adItem](ctx, db, prev)
		if err == nil || !strings.Contains(err.Error(), "both tables have rows") {
			t.Fatalf("err = %v, want an error saying both tables have rows", err)
		}
		if countRows(t, db, "ad_items") != 1 || countRows(t, db, "ad_old_items") != 1 {
			t.Fatal("refused adoption touched a table")
		}
	})

	t.Run("CurrentHasRowsPreviousEmpty", func(t *testing.T) {
		db := open(t)
		seed(t, db) // previous table exists, empty
		if err := orm.AutoMigrate[adItem](ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[adItem](db).Create(ctx, &adItem{Name: "new"}); err != nil {
			t.Fatal(err)
		}
		err := orm.AutoMigrate[adItem](ctx, db, prev)
		if err == nil ||
			!strings.Contains(err.Error(), `"ad_items" already has rows`) ||
			!strings.Contains(err.Error(), `previous table "ad_old_items" is empty`) ||
			!strings.Contains(err.Error(), "remove it from the model's previous table names") {
			t.Fatalf("err = %v, want it to name the table with rows, the empty previous table, and both fixes", err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": true})
	})

	t.Run("SeveralPrevious", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItemV0](ctx, db); err != nil {
			t.Fatal(err)
		}
		err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_older_items", "ad_old_items"))
		if err == nil || !strings.Contains(err.Error(), "ad_older_items") || !strings.Contains(err.Error(), "ad_old_items") {
			t.Fatalf("err = %v, want an error naming both previous tables", err)
		}
		assertTables(t, db, map[string]bool{"ad_items": false, "ad_old_items": true, "ad_older_items": true})
	})

	t.Run("MethodAndOptionMerge", func(t *testing.T) {
		// The method names ad_old_items (and the current name, which is skipped);
		// the option adds ad_older_items. Either alone is adopted …
		db := open(t)
		if err := orm.AutoMigrate[adItemV0](ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[adItemM](ctx, db, orm.WithPreviousTableNames("ad_older_items")); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_older_items": false})

		db = open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItemM](ctx, db); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})

		// … and with both present the merged list is ambiguous.
		db = open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItemV0](ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[adItemM](ctx, db, orm.WithPreviousTableNames("ad_older_items")); err == nil {
			t.Fatal("method + option naming two present tables: want an error")
		}
	})

	t.Run("EmptyName", func(t *testing.T) {
		db := open(t)
		if err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("")); err == nil {
			t.Fatal("empty previous name: want an error")
		}
		assertTables(t, db, map[string]bool{"ad_items": false})
	})

	t.Run("SearchSidecarAbsentAdopts", func(t *testing.T) {
		// A model that declares search indexes adopts when no sidecar exists yet;
		// AutoMigrate then provisions the sidecars on the adopted table.
		db := open(t)
		if _, err := db.ExecContext(ctx, `CREATE TABLE ad_old_docs (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[adDoc](ctx, db); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_docs": true, "ad_old_docs": false, "ad_docs_fts": true})
	})

	t.Run("SearchSidecarPresentRefused", func(t *testing.T) {
		db := open(t)
		if err := orm.AutoMigrate[adDocOld](ctx, db); err != nil { // provisions ad_old_docs_fts
			t.Fatal(err)
		}
		err := orm.AutoMigrate[adDoc](ctx, db)
		if err == nil || !strings.Contains(err.Error(), "ad_old_docs_fts") {
			t.Fatalf("err = %v, want a refusal naming the existing sidecar", err)
		}
		assertTables(t, db, map[string]bool{"ad_docs": false, "ad_old_docs": true, "ad_old_docs_fts": true})
	})

	t.Run("ViewIsNotAPreviousTable", func(t *testing.T) {
		db := open(t)
		for _, q := range []string{
			`CREATE TABLE ad_src (id INTEGER PRIMARY KEY, name TEXT)`,
			`CREATE VIEW ad_old_items AS SELECT id, name FROM ad_src`,
		} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err := orm.AutoMigrate[adItem](ctx, db, prev); err != nil {
			t.Fatalf("a view named like a previous table must be ignored: %v", err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true})
		if n := countRows(t, db, "ad_old_items"); n != 0 { // the view still resolves
			t.Fatalf("view rows = %d", n)
		}
	})

	t.Run("CaseInsensitiveNamesDeduplicated", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a")
		if err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("AD_OLD_ITEMS", "ad_old_items")); err != nil {
			t.Fatalf("two spellings of one SQLite table are one candidate: %v", err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
	})

	t.Run("PolymorphicValueRefused", func(t *testing.T) {
		db := open(t)
		if _, err := db.ExecContext(ctx, `CREATE TABLE ad_old_owners (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[adToy](ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[adToy](db).Create(ctx, &adToy{Name: "ball", OwnerID: 1, OwnerType: "ad_old_owners"}); err != nil {
			t.Fatal(err)
		}
		err := orm.AutoMigrate[adOwner](ctx, db)
		if err == nil || !strings.Contains(err.Error(), "polymorphicValue:ad_old_owners") {
			t.Fatalf("err = %v, want a polymorphic-value refusal with the fix", err)
		}
		assertTables(t, db, map[string]bool{"ad_owners": false, "ad_old_owners": true})
		// Pinning the value to the previous name keeps the children reachable.
		if err := orm.AutoMigrate[adOwnerPinned](ctx, db); err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_owners": true, "ad_old_owners": false})
	})

	t.Run("AutoMigrateAllConflictTouchesNothing", func(t *testing.T) {
		db := open(t)
		seed(t, db, "a")
		err := orm.AutoMigrateAll(ctx, db, []any{apParent{}, adClaimA{}, adClaimB{}})
		if err == nil || !strings.HasPrefix(err.Error(), `orm: cannot adopt "ad_old_items": `) {
			t.Fatalf("err = %v, want a conflicting-claim refusal", err)
		}
		assertTables(t, db, map[string]bool{"ad_old_items": true, "ad_claim_a": false, "ad_claim_b": false, "ap_parents": false})
	})
}

func dropTables(t *testing.T, db *liteorm.DB, tables ...string) {
	t.Helper()
	for _, tbl := range tables {
		if _, err := db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
}

func assertTables(t *testing.T, db *liteorm.DB, want map[string]bool) {
	t.Helper()
	have, err := orm.IntrospectTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for tbl, exists := range want {
		if slices.Contains(have, tbl) != exists {
			t.Errorf("table %q exists = %v, want %v (tables: %v)", tbl, !exists, exists, have)
		}
	}
}

func countRows(t *testing.T, db *liteorm.DB, table string) int64 {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT COUNT(*) FROM "+table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var n int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	return n
}
