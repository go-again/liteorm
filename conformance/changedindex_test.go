package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// chiBare is chi_item without indexes: each scenario adds the live ones by hand.
type chiBare struct {
	ID        int64
	DeletedAt sql.NullTime
	Name      string `gorm:"type:varchar(100)"`
}

func (chiBare) TableName() string { return "chi_item" }

type chiItem struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Name      string       `gorm:"type:varchar(100);unique"`
}

func (chiItem) TableName() string { return "chi_item" }

type chiFileBare struct {
	ID       int64
	FileType string `gorm:"type:varchar(50)"`
	FileName string `gorm:"type:varchar(50)"`
}

func (chiFileBare) TableName() string { return "chi_file" }

type chiFile struct {
	ID       int64
	FileType string `gorm:"type:varchar(50);index:idx_cv_file,priority:1"`
	FileName string `gorm:"type:varchar(50);index:idx_cv_file,priority:2"`
}

func (chiFile) TableName() string { return "chi_file" }

// liveBackendsWith is liveBackends with options for every handle, called again
// for as many handles on the same databases as a test needs.
func liveBackendsWith(t *testing.T, sqlitePath string, opts ...liteorm.Option) []liveDB {
	t.Helper()
	ctx := context.Background()
	var out []liveDB
	add := func(id conformance.BackendID, db *liteorm.DB, err error) {
		if err != nil {
			t.Fatalf("open %s: %v", id, err)
		}
		t.Cleanup(func() { _ = db.Close() })
		out = append(out, liveDB{id: id, db: db})
	}
	db, err := sqlite.Open(ctx, sqlitePath, opts...)
	add(conformance.BackendSQLite, db, err)
	if dsn := os.Getenv("LITEORM_PG_DSN"); dsn != "" {
		db, err := postgres.Open(ctx, dsn, opts...)
		add(conformance.BackendPostgres, db, err)
	}
	if dsn := os.Getenv("LITEORM_MYSQL_DSN"); dsn != "" {
		db, err := mysql.Open(ctx, dsn, opts...)
		add(conformance.BackendMySQL, db, err)
	}
	if dsn := os.Getenv("LITEORM_MARIADB_DSN"); dsn != "" {
		db, err := mysql.Open(ctx, dsn, opts...)
		add(conformance.BackendMariaDB, db, err)
	}
	if dsn := os.Getenv("LITEORM_MSSQL_DSN"); dsn != "" {
		db, err := mssql.Open(ctx, dsn, opts...)
		add(conformance.BackendMSSQL, db, err)
	}
	return out
}

// indexesLiveRows reports whether the server can limit a unique index to live
// rows, which MariaDB can't.
func indexesLiveRows(db *liteorm.DB) bool {
	f := db.Dialect().Features()
	return f.Has(dialect.FeatPartialIndex) || f.Has(dialect.FeatFunctionalIndex)
}

func indexNames(t *testing.T, sess liteorm.Session, table string) map[string]orm.IndexInfo {
	t.Helper()
	ixs, err := orm.IntrospectIndexes(context.Background(), sess, table)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]orm.IndexInfo{}
	for _, ix := range ixs {
		out[ix.Name] = ix
	}
	return out
}

// TestChangedIndexes: a live index that enforces another rule than the model's
// is left in place, logged and reported by AutoMigrate, and replaced when asked.
func TestChangedIndexes(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "chi.db"), liteorm.WithLogger(logger)) {
		db := b.db
		if !indexesLiveRows(db) {
			continue
		}
		q := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
		// old sets up the table as an earlier program left it: a unique index over
		// all rows and one soft-deleted row.
		old := func(t *testing.T, rows ...*chiBare) {
			t.Helper()
			dropTables(t, db, "chi_item")
			if err := orm.AutoMigrate[chiBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "CREATE UNIQUE INDEX "+q("idx_item_name")+" ON "+q("chi_item")+" ("+q("name")+")")
			for _, r := range rows {
				if err := orm.NewRepo[chiBare](db).Create(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			logs.Reset()
		}
		gone := func() *chiBare {
			var r chiBare
			r.Name, r.DeletedAt = "gone", sql.NullTime{Time: time.Now(), Valid: true}
			return &r
		}
		warnings := func() int { return strings.Count(logs.String(), "level=WARN") }
		t.Cleanup(func() { dropTables(t, db, "chi_item", "chi_file") })

		t.Run(string(b.id)+"/Report", func(t *testing.T) {
			old(t, gone())
			if err := orm.AutoMigrate[chiItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			if out := logs.String(); warnings() != 1 || !strings.Contains(out, "table=chi_item") ||
				!strings.Contains(out, "live_index=idx_item_name") || !strings.Contains(out, "model_index=ux_chi_item_name") ||
				!strings.Contains(out, "predicate: live none, model") {
				t.Errorf("want one warning naming the table, both indexes and the difference, got:\n%s", out)
			}
			ch, err := orm.Diff[chiItem](ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			var got []orm.IndexChange
			report := orm.WithChangedIndexReport(func(c orm.IndexChange) { got = append(got, c) })
			if err := orm.AutoMigrate[chiItem](ctx, db, report); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || !reflect.DeepEqual(got, ch.ChangedIndexes) {
				t.Errorf("reported %+v\nDiff has %+v", got, ch.ChangedIndexes)
			}
			if _, ok := indexNames(t, db, "chi_item")["idx_item_name"]; !ok {
				t.Error("AutoMigrate dropped the live index without being asked")
			}
			if err := orm.NewRepo[chiItem](db).Create(ctx, &chiItem{Name: "gone"}); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("Create = %v, want the live index to refuse a soft-deleted row's name", err)
			}
		})

		t.Run(string(b.id)+"/Replace", func(t *testing.T) {
			old(t, gone())
			reported := 0
			opts := []orm.MigrateOption{orm.WithReplaceChangedIndexes(), orm.WithChangedIndexReport(func(orm.IndexChange) { reported++ })}
			if err := orm.AutoMigrate[chiItem](ctx, db, opts...); err != nil {
				t.Fatal(err)
			}
			if warnings() != 0 || reported != 0 {
				t.Errorf("a replaced index was reported as left in place (%d calls):\n%s", reported, logs.String())
			}
			ixs := indexNames(t, db, "chi_item")
			ux, ok := ixs["ux_chi_item_name"]
			if _, kept := ixs["idx_item_name"]; kept || !ok || !ux.Unique || !strings.Contains(strings.ToLower(ux.Where), "deleted_at") {
				t.Errorf("indexes = %+v, want ux_chi_item_name over live rows and no idx_item_name", ixs)
			}
			if err := orm.NewRepo[chiItem](db).Create(ctx, &chiItem{Name: "gone"}); err != nil {
				t.Errorf("re-create a soft-deleted name: %v", err)
			}
			if ch, err := orm.Diff[chiItem](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff after the replacement = %+v, %v", ch, err)
			}
			if err := orm.AutoMigrate[chiItem](ctx, db, opts...); err != nil {
				t.Fatal(err)
			}
			if again := indexNames(t, db, "chi_item"); !reflect.DeepEqual(again, ixs) {
				t.Errorf("a second AutoMigrate changed the indexes: %+v -> %+v", ixs, again)
			}
		})

		t.Run(string(b.id)+"/FailedReplacementKeepsIndex", func(t *testing.T) {
			dropTables(t, db, "chi_item")
			if err := orm.AutoMigrate[chiBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			// The live index holds the model index's name but isn't unique, and two
			// live rows share a name, so the unique one can't be built.
			execAll(t, db, "CREATE INDEX "+q("ux_chi_item_name")+" ON "+q("chi_item")+" ("+q("name")+")")
			for range 2 {
				if err := orm.NewRepo[chiBare](db).Create(ctx, &chiBare{Name: "dup"}); err != nil {
					t.Fatal(err)
				}
			}
			before := indexNames(t, db, "chi_item")
			if err := orm.AutoMigrate[chiItem](ctx, db, orm.WithReplaceChangedIndexes()); err == nil {
				t.Fatal("AutoMigrate built a unique index over duplicate rows")
			}
			after := indexNames(t, db, "chi_item")
			if !reflect.DeepEqual(after["ux_chi_item_name"], before["ux_chi_item_name"]) || after["ux_chi_item_name"].Name == "" {
				t.Errorf("after the failure the indexes are %+v, want the original %+v", after, before)
			}
			if db.Dialect().Features().Has(dialect.FeatTransactionalDDL) && len(after) != len(before) {
				t.Errorf("the failure left part of the changes: %+v -> %+v", before, after)
			}
		})

		t.Run(string(b.id)+"/SameNameOtherColumns", func(t *testing.T) {
			dropTables(t, db, "chi_file", "chi_item")
			if err := orm.AutoMigrate[chiFileBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "CREATE INDEX "+q("idx_cv_file")+" ON "+q("chi_file")+" ("+q("file_type")+")")
			var got []orm.IndexChange
			report := orm.WithChangedIndexReport(func(c orm.IndexChange) { got = append(got, c) })
			models := []any{chiItem{}, chiFile{}}
			if err := orm.AutoMigrateAll(ctx, db, models, report); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Table != "chi_file" || got[0].Live.Name != "idx_cv_file" || got[0].Model.Name != "idx_cv_file" || !strings.Contains(got[0].Difference, "file_name") {
				t.Errorf("reported %+v, want idx_cv_file and the column it lacks", got)
			}
			if err := orm.AutoMigrateAll(ctx, db, models, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			if ix := indexNames(t, db, "chi_file")["idx_cv_file"]; !reflect.DeepEqual(ix.Columns, []string{"file_type", "file_name"}) {
				t.Errorf("idx_cv_file = %+v, want (file_type, file_name)", ix)
			}
		})
	}
}

// chiUnique has a unique column the older table declared as a constraint.
type chiUnique struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Name      string       `gorm:"type:varchar(100);unique"`
}

func (chiUnique) TableName() string { return "chi_unique" }

// TestReplaceUniqueConstraint: a UNIQUE table constraint is a changed index too.
// It is replaced where the server can drop one, and on SQLite, which can't, it
// is left and reported.
func TestReplaceUniqueConstraint(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !indexesLiveRows(b.db) {
				t.Skip("a soft-delete model's unique index covers all rows on this server, as the live one does")
			}
			dropTables(t, b.db, "chi_unique")
			t.Cleanup(func() { dropTables(t, b.db, "chi_unique") })
			ddl := map[conformance.BackendID]string{
				conformance.BackendSQLite:   "CREATE TABLE chi_unique (id INTEGER PRIMARY KEY, deleted_at DATETIME, name TEXT, UNIQUE (name))",
				conformance.BackendPostgres: "CREATE TABLE chi_unique (id BIGSERIAL PRIMARY KEY, deleted_at TIMESTAMPTZ, name VARCHAR(100), UNIQUE (name))",
				conformance.BackendMySQL:    "CREATE TABLE chi_unique (id BIGINT AUTO_INCREMENT PRIMARY KEY, deleted_at DATETIME(6), name VARCHAR(100), UNIQUE (name))",
				conformance.BackendMSSQL:    "CREATE TABLE chi_unique (id BIGINT IDENTITY PRIMARY KEY, deleted_at DATETIMEOFFSET, name NVARCHAR(100), UNIQUE (name))",
			}
			execAll(t, b.db, ddl[b.id])
			reported := 0
			err := orm.AutoMigrate[chiUnique](ctx, b.db, orm.WithReplaceChangedIndexes(),
				orm.WithChangedIndexReport(func(orm.IndexChange) { reported++ }))
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if b.id == conformance.BackendSQLite {
				want = 1
			}
			_, replaced := indexNames(t, b.db, "chi_unique")["ux_chi_unique_name"]
			if reported != want || replaced == (want == 1) {
				t.Errorf("reported %d (want %d), replaced %v", reported, want, replaced)
			}
		})
	}
}
