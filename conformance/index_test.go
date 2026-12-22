package conformance_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// ixcComposite declares a composite index and a composite unique index by
// sharing a name across fields, with an explicit key order.
type ixcComposite struct {
	ID       int64
	FileType string `gorm:"index:ixc_cv_file,priority:2"`
	FileName string `gorm:"index:ixc_cv_file,priority:1"`
	A        string `orm:"a,uniqueindex:ixc_ab"`
	B        string `orm:"b,uniqueindex:ixc_ab"`
}

func (ixcComposite) TableName() string { return "ixc_composite" }

// ixcBare is ixc_items with no indexes; each scenario starts from it and adds
// live indexes by hand before migrating an indexed variant.
type ixcBare struct {
	ID        int64
	A         string
	B         string
	Code      string
	X         string
	DeletedAt sql.NullTime `orm:"deleted_at"`
}

func (ixcBare) TableName() string { return "ixc_items" }

type ixcIndexed struct {
	ID        int64
	A         string
	B         string
	Code      string `orm:"code,notnull,unique"`
	X         string `orm:"x,index"`
	DeletedAt sql.NullTime
}

func (ixcIndexed) TableName() string { return "ixc_items" }

type ixcSoft struct {
	ID        int64
	A         string
	B         string
	Code      string `orm:"code,unique"`
	X         string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixcSoft) TableName() string { return "ixc_items" }

type ixcPair struct {
	ID        int64
	A         string `orm:"a,index:ixc_pair:1"`
	B         string `orm:"b,index:ixc_pair:2"`
	Code      string
	X         string
	DeletedAt sql.NullTime
}

func (ixcPair) TableName() string { return "ixc_items" }

// ixcSoftPair is a composite unique index on a soft-delete model (on MySQL, a
// multi-part functional index).
type ixcSoftPair struct {
	ID        int64
	A         string `orm:"a,uniqueindex:ixc_sab"`
	B         string `orm:"b,uniqueindex:ixc_sab"`
	Code      string
	X         string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixcSoftPair) TableName() string { return "ixc_items" }

type ixcCodeIndexed struct {
	ID        int64
	A         string
	B         string
	Code      string `orm:"code,index"`
	X         string
	DeletedAt sql.NullTime
}

func (ixcCodeIndexed) TableName() string { return "ixc_items" }

// ixcCodeLive adds a partial index next to the plain one on the same column.
type ixcCodeLive struct {
	ID        int64
	A         string
	B         string
	Code      string `gorm:"index;index:ixc_code_live,where:code <> 'gone'"`
	X         string
	DeletedAt sql.NullTime
}

func (ixcCodeLive) TableName() string { return "ixc_items" }

// ixcCatalogForms declares partial indexes whose predicates a catalog stores in
// another spelling: a negative constant, IN lists (one element and several),
// and an IN list on a varchar column, which Postgres stores as
// (col)::text = ANY ((ARRAY[…])::text[]).
type ixcCatalogForms struct {
	ID        int64
	A         string `gorm:"index:ixc_neg,where:id > -1"`
	B         string `gorm:"index:ixc_in,where:code IN ('a'\\, 'b');index:ixc_in1,where:code IN ('a')"`
	Code      string
	X         string
	Kind      string `gorm:"type:varchar(20);index:ixc_kind_in,where:kind IN ('a'\\, 'b')"`
	DeletedAt sql.NullTime
}

func (ixcCatalogForms) TableName() string { return "ixc_items" }

// ixcCatalogRanges declares partial indexes with NOT IN and BETWEEN predicates,
// which SQL Server's filtered indexes don't accept.
type ixcCatalogRanges struct {
	ID        int64
	A         string `gorm:"index:ixc_between,where:id BETWEEN 1 AND 5"`
	B         string `gorm:"index:ixc_not_between,where:id NOT BETWEEN 1 AND 5"`
	Code      string `gorm:"index:ixc_not_in,where:code NOT IN ('a'\\, 'b')"`
	X         string
	Kind      string `gorm:"type:varchar(20);index:ixc_kind_not_in,where:kind NOT IN ('a'\\, 'b')"`
	DeletedAt sql.NullTime
}

func (ixcCatalogRanges) TableName() string { return "ixc_items" }

// ixcSoftTwice declares two unique indexes on one column of a soft-delete model.
type ixcSoftTwice struct {
	ID        int64
	A         string
	B         string
	Code      string `gorm:"unique;uniqueIndex:ixc_code2"`
	X         string
	DeletedAt sql.NullTime `gorm:"softDelete"`
}

func (ixcSoftTwice) TableName() string { return "ixc_items" }

// ixcSoftUniqueIndexed tags one column of a soft-delete model both unique and
// index: the unique index covers live rows only, so the plain index stays.
type ixcSoftUniqueIndexed struct {
	ID        int64
	A         string
	B         string
	Code      string `orm:"code,unique,index"`
	X         string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixcSoftUniqueIndexed) TableName() string { return "ixc_items" }

func TestIndexesSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "ix.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	indexScenarios(t, conformance.BackendSQLite, db)
}

func TestIndexesPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres index suite")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	indexScenarios(t, conformance.BackendPostgres, db)
}

func TestIndexesMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL index suite")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	indexScenarios(t, conformance.BackendMySQL, db)
}

// TestIndexesMariaDB runs the index suite against MariaDB (no functional
// indexes, no STATISTICS.EXPRESSION) when LITEORM_MARIADB_DSN is set.
func TestIndexesMariaDB(t *testing.T) {
	dsn := os.Getenv("LITEORM_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MARIADB_DSN to run the MariaDB index suite")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if db.Dialect().Features().Has(dialect.FeatFunctionalIndex) {
		t.Fatal("LITEORM_MARIADB_DSN points at a server with functional indexes")
	}
	indexScenarios(t, conformance.BackendMySQL, db)
}

func TestIndexesMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the MSSQL index suite")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	indexScenarios(t, conformance.BackendMSSQL, db)
}

func indexScenarios(t *testing.T, id conformance.BackendID, db *liteorm.DB) {
	ctx := context.Background()
	d := db.Dialect()
	// scoped: unique indexes on soft-delete models cover live rows only. MySQL
	// servers without functional indexes (MariaDB, MySQL < 8.0.13) build a plain
	// unique index instead.
	partial := d.Features().Has(dialect.FeatPartialIndex) // a where: predicate needs a partial index
	scoped := partial || d.Features().Has(dialect.FeatFunctionalIndex)
	q := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
	exec := func(t *testing.T, stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			if _, err := db.ExecContext(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	defs := func(t *testing.T, table string) []orm.IndexInfo {
		t.Helper()
		ixs, err := orm.IntrospectIndexes(ctx, db, table)
		if err != nil {
			t.Fatal(err)
		}
		return ixs
	}
	// fresh resets ixc_items to the index-free shape and applies setup DDL.
	fresh := func(t *testing.T, setup ...string) {
		t.Helper()
		exec(t, "DROP TABLE IF EXISTS "+q("ixc_items"))
		if err := orm.AutoMigrate[ixcBare](ctx, db); err != nil {
			t.Fatal(err)
		}
		exec(t, setup...)
	}
	t.Cleanup(func() {
		for _, tbl := range []string{"ixc_items", "ixc_composite"} {
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+q(tbl))
		}
	})
	// migrateNoop runs AutoMigrate[T] twice and returns the live indexes after
	// the first run, failing if the second run changes them.
	type migrator func(context.Context, liteorm.Session, ...orm.MigrateOption) error
	migrateNoop := func(t *testing.T, m migrator, table string) []orm.IndexInfo {
		t.Helper()
		if err := m(ctx, db); err != nil {
			t.Fatalf("AutoMigrate: %v", err)
		}
		after := defs(t, table)
		if err := m(ctx, db); err != nil {
			t.Fatalf("second AutoMigrate: %v", err)
		}
		if again := defs(t, table); !reflect.DeepEqual(again, after) {
			t.Fatalf("re-running AutoMigrate changed indexes: %+v -> %+v", after, again)
		}
		return after
	}
	// applyUp executes GenerateMigration's up SQL, skipping comment lines.
	applyUp := func(t *testing.T, up string) {
		t.Helper()
		for line := range strings.SplitSeq(up, "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
				exec(t, strings.TrimSuffix(line, ";"))
			}
		}
	}
	find := func(ixs []orm.IndexInfo, name string) *orm.IndexInfo {
		for i := range ixs {
			if strings.EqualFold(ixs[i].Name, name) {
				return &ixs[i]
			}
		}
		return nil
	}

	t.Run("CompositeBySharedName", func(t *testing.T) {
		exec(t, "DROP TABLE IF EXISTS "+q("ixc_composite"))
		ixs := migrateNoop(t, orm.AutoMigrate[ixcComposite], "ixc_composite")
		cv, ab := find(ixs, "ixc_cv_file"), find(ixs, "ixc_ab")
		if cv == nil || cv.Unique || !slices.Equal(cv.Columns, []string{"file_name", "file_type"}) {
			t.Errorf("ixc_cv_file = %+v, want non-unique (file_name, file_type)", cv)
		}
		if ab == nil || !ab.Unique || !slices.Equal(ab.Columns, []string{"a", "b"}) {
			t.Errorf("ixc_ab = %+v, want unique (a, b)", ab)
		}
	})

	t.Run("MatchByDefinitionUnderAnyName", func(t *testing.T) {
		fresh(t,
			"CREATE UNIQUE INDEX "+q("other_code")+" ON "+q("ixc_items")+" ("+q("code")+")",
			"CREATE INDEX "+q("other_x")+" ON "+q("ixc_items")+" ("+q("x")+")")
		if ixs := migrateNoop(t, orm.AutoMigrate[ixcIndexed], "ixc_items"); len(ixs) != 2 {
			t.Errorf("indexes = %+v, want only the two pre-existing ones", ixs)
		}
		ch, err := orm.Diff[ixcIndexed](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.AddedIndexes) != 0 || len(ch.ChangedIndexes) != 0 {
			t.Errorf("index drift = %+v / %+v", ch.AddedIndexes, ch.ChangedIndexes)
		}
	})

	t.Run("UniqueConstraintMatches", func(t *testing.T) {
		if id == conformance.BackendSQLite {
			t.Skip("SQLite cannot add a table constraint to an existing table (covered by the backend's own tests)")
		}
		fresh(t, "ALTER TABLE "+q("ixc_items")+" ADD CONSTRAINT "+q("uni_ixc_items_code")+" UNIQUE ("+q("code")+")")
		ixs := migrateNoop(t, orm.AutoMigrate[ixcIndexed], "ixc_items")
		if find(ixs, "ux_ixc_items_code") != nil {
			t.Errorf("AutoMigrate duplicated the UNIQUE constraint: %+v", ixs)
		}
	})

	t.Run("SoftDeleteUniqueIsStableAndSupersedesFullUnique", func(t *testing.T) {
		fresh(t)
		ixs := migrateNoop(t, orm.AutoMigrate[ixcSoft], "ixc_items")
		if find(ixs, "ux_ixc_items_code") == nil || find(ixs, "ix_ixc_items_deleted_at") == nil {
			t.Fatalf("indexes = %+v, want the live-rows unique and the soft-delete index", ixs)
		}
		if ch, _ := orm.Diff[ixcSoft](ctx, db); !ch.Empty() {
			t.Errorf("a freshly migrated soft-delete model reports drift: %+v", ch)
		}

		fresh(t, "CREATE UNIQUE INDEX "+q("idx_ixc_items_code")+" ON "+q("ixc_items")+" ("+q("code")+")")
		ixs = migrateNoop(t, orm.AutoMigrate[ixcSoft], "ixc_items")
		if find(ixs, "ux_ixc_items_code") != nil {
			t.Errorf("AutoMigrate added a second unique index on code: %+v", ixs)
		}
		repo := orm.NewRepo[ixcSoft](db)
		if !scoped {
			// The full unique index is the model's index here: nothing to converge,
			// and a soft-deleted value stays taken.
			if ch, _ := orm.Diff[ixcSoft](ctx, db); !ch.Empty() {
				t.Errorf("drift = %+v", ch)
			}
			a := ixcSoft{Code: "c1"}
			if err := repo.Create(ctx, &a); err != nil {
				t.Fatal(err)
			}
			if err := repo.Delete(ctx, &a); err != nil {
				t.Fatal(err)
			}
			if err := repo.Create(ctx, &ixcSoft{Code: "c1"}); !liteorm.IsUniqueViolation(err) {
				t.Errorf("without live-rows unique indexes a soft-deleted value stays taken: err = %v", err)
			}
			return
		}
		ch, err := orm.Diff[ixcSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.ChangedIndexes) != 1 || !strings.EqualFold(ch.ChangedIndexes[0].Live.Name, "idx_ixc_items_code") {
			t.Fatalf("changed = %+v, want idx_ixc_items_code superseded", ch.ChangedIndexes)
		}
		up, _, err := orm.GenerateMigration[ixcSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		applyUp(t, up)
		if ch, _ := orm.Diff[ixcSoft](ctx, db); len(ch.ChangedIndexes) != 0 || len(ch.AddedIndexes) != 0 {
			t.Errorf("after applying the migration: %+v", ch)
		}
		// The converged unique index still releases soft-deleted values.
		a := ixcSoft{Code: "c1"}
		if err := repo.Create(ctx, &a); err != nil {
			t.Fatal(err)
		}
		if err := repo.Delete(ctx, &a); err != nil {
			t.Fatal(err)
		}
		if err := repo.Create(ctx, &ixcSoft{Code: "c1"}); err != nil {
			t.Errorf("re-using a soft-deleted unique value: %v", err)
		}
	})

	t.Run("ColumnOrderMatters", func(t *testing.T) {
		fresh(t, "CREATE INDEX "+q("ixc_ba")+" ON "+q("ixc_items")+" ("+q("b")+", "+q("a")+")")
		ixs := migrateNoop(t, orm.AutoMigrate[ixcPair], "ixc_items")
		if p := find(ixs, "ixc_pair"); p == nil || !slices.Equal(p.Columns, []string{"a", "b"}) {
			t.Errorf("indexes = %+v, want ixc_pair (a, b) created", ixs)
		}
	})

	t.Run("SameNameDifferentDefinition", func(t *testing.T) {
		fresh(t, "CREATE INDEX "+q("ixc_pair")+" ON "+q("ixc_items")+" ("+q("a")+")")
		ixs := migrateNoop(t, orm.AutoMigrate[ixcPair], "ixc_items")
		if p := find(ixs, "ixc_pair"); p == nil || !slices.Equal(p.Columns, []string{"a"}) {
			t.Fatalf("indexes = %+v, want the leftover ixc_pair (a) untouched", ixs)
		}
		up, _, err := orm.GenerateMigration[ixcPair](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		applyUp(t, up)
		if p := find(defs(t, "ixc_items"), "ixc_pair"); p == nil || !slices.Equal(p.Columns, []string{"a", "b"}) {
			t.Errorf("after applying the migration: ixc_pair = %+v", p)
		}
	})

	t.Run("CompositeSoftDeleteUnique", func(t *testing.T) {
		fresh(t)
		ixs := migrateNoop(t, orm.AutoMigrate[ixcSoftPair], "ixc_items")
		sab := find(ixs, "ixc_sab")
		if sab == nil || !sab.Unique || !slices.Equal(sab.Columns, []string{"a", "b"}) || (sab.Where != "") != scoped {
			t.Fatalf("ixc_sab = %+v, want unique (a, b), scoped to live rows: %v", sab, scoped)
		}
		if ch, _ := orm.Diff[ixcSoftPair](ctx, db); !ch.Empty() {
			t.Errorf("a freshly migrated composite soft-delete unique reports drift: %+v", ch)
		}
		repo := orm.NewRepo[ixcSoftPair](db)
		first := ixcSoftPair{A: "x", B: "y"}
		if err := repo.Create(ctx, &first); err != nil {
			t.Fatal(err)
		}
		if err := repo.Create(ctx, &ixcSoftPair{A: "x", B: "y"}); !liteorm.IsUniqueViolation(err) {
			t.Errorf("live duplicate pair: err = %v, want a unique violation", err)
		}
		if err := repo.Delete(ctx, &first); err != nil {
			t.Fatal(err)
		}
		err := repo.Create(ctx, &ixcSoftPair{A: "x", B: "y"})
		if scoped && err != nil {
			t.Errorf("re-using a soft-deleted pair: %v", err)
		}
		if !scoped && !liteorm.IsUniqueViolation(err) {
			t.Errorf("without live-rows unique indexes a soft-deleted pair stays taken: err = %v", err)
		}
	})

	t.Run("PartialIndexNextToPlainOne", func(t *testing.T) {
		fresh(t)
		if err := orm.AutoMigrate[ixcCodeIndexed](ctx, db); err != nil {
			t.Fatal(err)
		}
		if !partial {
			if err := orm.AutoMigrate[ixcCodeLive](ctx, db); err == nil {
				t.Error("a where: index must be an error on MySQL")
			}
			return
		}
		ixs := migrateNoop(t, orm.AutoMigrate[ixcCodeLive], "ixc_items")
		if find(ixs, "ix_ixc_items_code") == nil || find(ixs, "ixc_code_live") == nil || find(ixs, "ixc_code_live").Where == "" {
			t.Fatalf("indexes = %+v, want the plain index kept and the partial one created", ixs)
		}
		ch, err := orm.Diff[ixcCodeLive](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if !ch.Empty() {
			t.Errorf("the catalog's rendering of the predicate is reported as drift: %+v", ch)
		}
	})

	t.Run("PredicateCatalogForms", func(t *testing.T) {
		if !partial {
			t.Skip("no partial indexes")
		}
		check := func(t *testing.T, m migrator, diff func(context.Context, liteorm.Session) (orm.Changes, error)) {
			t.Helper()
			fresh(t)
			migrateNoop(t, m, "ixc_items")
			ch, err := diff(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if !ch.Empty() {
				t.Errorf("the catalog's rendering of a predicate is reported as drift: %+v", ch)
			}
		}
		check(t, orm.AutoMigrate[ixcCatalogForms], orm.Diff[ixcCatalogForms])
		if up, _, err := orm.GenerateMigration[ixcCatalogForms](ctx, db); err != nil || strings.Contains(up, "INDEX") {
			t.Errorf("GenerateMigration after AutoMigrate = %q, %v; want no index statements", up, err)
		}
		if id != conformance.BackendMSSQL {
			check(t, orm.AutoMigrate[ixcCatalogRanges], orm.Diff[ixcCatalogRanges])
		}
	})

	t.Run("SupersedeClaimsLiveIndexOnce", func(t *testing.T) {
		if id == conformance.BackendSQLite {
			t.Skip("SQLite cannot add a table constraint to an existing table (covered by the backend's own tests)")
		}
		fresh(t, "ALTER TABLE "+q("ixc_items")+" ADD CONSTRAINT "+q("uni_ixc_items_code")+" UNIQUE ("+q("code")+")")
		ixs := migrateNoop(t, orm.AutoMigrate[ixcSoftTwice], "ixc_items")
		if find(ixs, "ixc_code2") == nil {
			t.Errorf("ixc_code2 was not created: %+v", ixs)
		}
		up, _, err := orm.GenerateMigration[ixcSoftTwice](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(up, "uni_ixc_items_code"); n > 1 {
			t.Errorf("the constraint is dropped %d times:\n%s", n, up)
		}
	})

	t.Run("SoftDeleteUniqueKeepsPlainIndex", func(t *testing.T) {
		fresh(t)
		ixs := migrateNoop(t, orm.AutoMigrate[ixcSoftUniqueIndexed], "ixc_items")
		ux, ix := find(ixs, "ux_ixc_items_code"), find(ixs, "ix_ixc_items_code")
		if ux == nil || !ux.Unique || !slices.Equal(ux.Columns, []string{"code"}) {
			t.Errorf("ux_ixc_items_code = %+v, want unique (code)", ux)
		} else if scoped && ux.Where == "" {
			t.Errorf("ux_ixc_items_code = %+v, want it scoped to live rows", ux)
		}
		if ix == nil || ix.Unique || ix.Where != "" || !slices.Equal(ix.Columns, []string{"code"}) {
			t.Errorf("ix_ixc_items_code = %+v, want a plain index on (code)", ix)
		}
		ch, err := orm.Diff[ixcSoftUniqueIndexed](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.AddedIndexes) != 0 || len(ch.ChangedIndexes) != 0 || len(ch.RemovedIndexes) != 0 {
			t.Errorf("index drift = %+v / %+v / %+v", ch.AddedIndexes, ch.ChangedIndexes, ch.RemovedIndexes)
		}
	})

	t.Run("UnmatchedLiveIndexReported", func(t *testing.T) {
		fresh(t,
			"CREATE UNIQUE INDEX "+q("ux_old_a")+" ON "+q("ixc_items")+" ("+q("a")+")",
			"CREATE UNIQUE INDEX "+q("ux_old_b")+" ON "+q("ixc_items")+" ("+q("b")+")")
		migrateNoop(t, orm.AutoMigrate[ixcPair], "ixc_items")
		ch, err := orm.Diff[ixcPair](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range ch.RemovedIndexes {
			names = append(names, strings.ToLower(r.Name))
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"ux_old_a", "ux_old_b"}) || ch.Empty() {
			t.Errorf("removed = %v, want ux_old_a and ux_old_b", names)
		}
		up, _, err := orm.GenerateMigration[ixcPair](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(up, "\n") {
			if strings.Contains(line, "ux_old_") && !strings.HasPrefix(line, "--") {
				t.Errorf("an unmatched index is dropped uncommented: %s", line)
			}
		}
	})
}
