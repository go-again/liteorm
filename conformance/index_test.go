package conformance_test

import (
	"context"
	"database/sql"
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
	Code      string `orm:"code,unique"`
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

func TestIndexesSQLite(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "ix.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	indexScenarios(t, db)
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
	indexScenarios(t, db)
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
	indexScenarios(t, db)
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
	indexScenarios(t, db)
}

func indexScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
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
		ixs, err := orm.IntrospectIndexDefinitions(ctx, db, table)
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
		if again := defs(t, table); len(again) != len(after) {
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
		if db.Dialect().Name() == "sqlite" {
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
		repo := orm.NewRepo[ixcSoft](db)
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
}
