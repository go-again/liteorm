package conformance_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/gen"
	"liteorm.org/orm"
)

// gormFixtureDDL is the schema gorm's SQLite AutoMigrate creates for
// gormFixtureSource: a unique constraint (backed by sqlite_autoindex_*),
// unnamed and named indexes, shared names forming composite indexes (one with
// priorities), gorm.Model's deleted_at index, and a belongs-to foreign key.
var gormFixtureDDL = []string{
	"CREATE TABLE `alb_snippets` (`id` integer PRIMARY KEY AUTOINCREMENT,`created_at` datetime,`updated_at` datetime,`deleted_at` datetime,`name` text,`email` text,`tls_mode` text NOT NULL DEFAULT \"\",`host` text,`file_type` text,`file_name` text,`a` text,`b` text,`p1` text,`p2` text,CONSTRAINT `uni_alb_snippets_email` UNIQUE (`email`))",
	"CREATE UNIQUE INDEX `idx_a_b` ON `alb_snippets`(`a`,`b`)",
	"CREATE INDEX `idx_alb_snippets_deleted_at` ON `alb_snippets`(`deleted_at`)",
	"CREATE INDEX `idx_alb_snippets_host` ON `alb_snippets`(`host`)",
	"CREATE UNIQUE INDEX `idx_alb_snippets_name` ON `alb_snippets`(`name`)",
	"CREATE INDEX `idx_cv_file` ON `alb_snippets`(`file_type`,`file_name`)",
	"CREATE INDEX `idx_prio` ON `alb_snippets`(`p2`,`p1`)",
	"CREATE TABLE `ha_proxy_http_s_rules` (`id` integer PRIMARY KEY AUTOINCREMENT,`alb_snippet_id` integer,`api_key` text,CONSTRAINT `fk_ha_proxy_http_s_rules_alb_snippet` FOREIGN KEY (`alb_snippet_id`) REFERENCES `alb_snippets`(`id`))",
	"CREATE INDEX `idx_ha_proxy_http_s_rules_api_key` ON `ha_proxy_http_s_rules`(`api_key`)",
	"INSERT INTO `alb_snippets` (`name`,`email`,`tls_mode`,`host`) VALUES ('one','one@x.io','strict','h1')",
	"INSERT INTO `ha_proxy_http_s_rules` (`alb_snippet_id`,`api_key`) VALUES (1,'k1')",
}

// gormFixtureSource is the gorm model source behind gormFixtureDDL.
const gormFixtureSource = `package models

import "gorm.io/gorm"

type ALBSnippet struct {
	gorm.Model
	Name     string ` + "`gorm:\"uniqueIndex\"`" + `
	Email    string ` + "`gorm:\"unique\"`" + `
	TLSMode  string ` + "`gorm:\"not null;default:''\"`" + `
	Host     string ` + "`gorm:\"index\"`" + `
	FileType string ` + "`gorm:\"index:idx_cv_file\"`" + `
	FileName string ` + "`gorm:\"index:idx_cv_file\"`" + `
	A        string ` + "`gorm:\"uniqueIndex:idx_a_b\"`" + `
	B        string ` + "`gorm:\"uniqueIndex:idx_a_b\"`" + `
	P1       string ` + "`gorm:\"index:idx_prio,priority:2\"`" + `
	P2       string ` + "`gorm:\"index:idx_prio,priority:1\"`" + `
}

type HAProxyHTTPSRule struct {
	ID           uint
	ALBSnippetID uint
	ALBSnippet   ALBSnippet
	APIKey       string ` + "`gorm:\"index\"`" + `
}
`

// gfSnippet is the gorm model carried over unchanged (gorm.Model spelled out,
// as it can't be imported here), read under GormNaming.
type gfSnippet struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index"`
	Name      string       `gorm:"uniqueIndex"`
	Email     string       `gorm:"unique"`
	TLSMode   string       `gorm:"not null;default:''"`
	Host      string       `gorm:"index"`
	FileType  string       `gorm:"index:idx_cv_file"`
	FileName  string       `gorm:"index:idx_cv_file"`
	A         string       `gorm:"uniqueIndex:idx_a_b"`
	B         string       `gorm:"uniqueIndex:idx_a_b"`
	P1        string       `gorm:"index:idx_prio,priority:2"`
	P2        string       `gorm:"index:idx_prio,priority:1"`
}

func (gfSnippet) TableName() string { return "alb_snippets" }

// gfSoftSnippet is gfSnippet with gorm.DeletedAt's soft delete.
type gfSoftSnippet struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index;softDelete"`
	Name      string       `gorm:"uniqueIndex"`
	Email     string       `gorm:"unique"`
	TLSMode   string       `gorm:"not null;default:''"`
	Host      string       `gorm:"index"`
	FileType  string       `gorm:"index:idx_cv_file"`
	FileName  string       `gorm:"index:idx_cv_file"`
	A         string       `gorm:"uniqueIndex:idx_a_b"`
	B         string       `gorm:"uniqueIndex:idx_a_b"`
	P1        string       `gorm:"index:idx_prio,priority:2"`
	P2        string       `gorm:"index:idx_prio,priority:1"`
}

func (gfSoftSnippet) TableName() string { return "alb_snippets" }

// gfRule leaves its acronym fields untagged; GormNaming names them as gorm did.
// (gorm infers a belongs-to key from the field name, LiteORM from the type
// name; the two only differ here because the test's type isn't ALBSnippet.)
type gfRule struct {
	ID           uint
	ALBSnippetID uint
	ALBSnippet   gfSnippet `gorm:"foreignKey:ALBSnippetID"`
	APIKey       string    `gorm:"index"`
}

func (gfRule) TableName() string { return "ha_proxy_http_s_rules" }

// gfPortedSnippet and gfPortedRule are what the porter makes of
// gormFixtureSource (gorm.Model spelled out), read under the default naming.
type gfPortedSnippet struct {
	ID        uint         `orm:"id,pk"`
	CreatedAt time.Time    `orm:"created_at"`
	UpdatedAt time.Time    `orm:"updated_at"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Name      string       `orm:"name,uniqueindex::includedeleted"`
	Email     string       `orm:"email,uniqueindex::includedeleted"`
	TLSMode   string       `orm:"tls_mode,notnull,default:'',omitzero"`
	Host      string       `orm:"host,index"`
	FileType  string       `orm:"file_type,index:idx_cv_file"`
	FileName  string       `orm:"file_name,index:idx_cv_file"`
	A         string       `orm:"a,uniqueindex:idx_a_b:includedeleted"`
	B         string       `orm:"b,uniqueindex:idx_a_b:includedeleted"`
	P1        string       `orm:"p1,index:idx_prio:2"`
	P2        string       `orm:"p2,index:idx_prio:1"`
}

func (gfPortedSnippet) TableName() string { return "alb_snippets" }

type gfPortedRule struct {
	ID           uint            `orm:"id"`
	ALBSnippetID uint            `orm:"alb_snippet_id"`
	ALBSnippet   gfPortedSnippet `orm:"fk:alb_snippet_id"`
	APIKey       string          `orm:"api_key,index"`
}

func (gfPortedRule) TableName() string { return "ha_proxy_http_s_rules" }

// gfRenamedSnippet is gfSnippet under a new table name that declares gorm's.
type gfRenamedSnippet struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index"`
	Name      string       `gorm:"uniqueIndex"`
	Email     string       `gorm:"unique"`
	TLSMode   string       `gorm:"not null;default:''"`
	Host      string       `gorm:"index"`
	FileType  string       `gorm:"index:idx_cv_file"`
	FileName  string       `gorm:"index:idx_cv_file"`
	A         string       `gorm:"uniqueIndex:idx_a_b"`
	B         string       `gorm:"uniqueIndex:idx_a_b"`
	P1        string       `gorm:"index:idx_prio,priority:2"`
	P2        string       `gorm:"index:idx_prio,priority:1"`
}

func (gfRenamedSnippet) TableName() string            { return "snippets" }
func (gfRenamedSnippet) PreviousTableNames() []string { return []string{"alb_snippets"} }

// openGormFixture opens a SQLite database holding gormFixtureDDL.
func openGormFixture(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "gorm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range gormFixtureDDL {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return db
}

// sqliteObjects returns every schema object's type, name, table and SQL.
func sqliteObjects(t *testing.T, db *liteorm.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var typ, name, tbl, ddl string
		if err := rows.Scan(&typ, &name, &tbl, &ddl); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{typ, name, tbl, ddl}, " | "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func useGormNaming(t *testing.T) {
	t.Helper()
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
}

// migrateTwiceUnchanged runs AutoMigrate for models twice and fails if either
// run changed the schema.
func migrateTwiceUnchanged(t *testing.T, db *liteorm.DB, models ...any) {
	t.Helper()
	before := sqliteObjects(t, db)
	for run := 1; run <= 2; run++ {
		if err := orm.AutoMigrateAll(context.Background(), db, models); err != nil {
			t.Fatalf("AutoMigrate run %d: %v", run, err)
		}
		if after := sqliteObjects(t, db); !slices.Equal(before, after) {
			t.Fatalf("AutoMigrate run %d changed the gorm schema:\nbefore %q\nafter  %q", run, before, after)
		}
	}
}

func requireEmptyDiff[T any](t *testing.T, db *liteorm.DB) {
	t.Helper()
	ch, err := orm.Diff[T](context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Empty() {
		t.Errorf("Diff[%T] not empty: %+v", *new(T), ch)
	}
	up, _, err := orm.GenerateMigration[T](context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(up) != "" {
		t.Errorf("GenerateMigration[%T] up = %q, want nothing", *new(T), up)
	}
}

// TestGormFixtureUnderGormNaming: a gorm database opened by its unchanged gorm
// models under GormNaming migrates without a single DDL statement, and Diff
// finds nothing to converge. Unnamed indexes carry gorm's own names.
func TestGormFixtureUnderGormNaming(t *testing.T) {
	useGormNaming(t)
	db := openGormFixture(t)
	migrateTwiceUnchanged(t, db, gfSnippet{}, gfRule{})
	requireEmptyDiff[gfSnippet](t, db)
	requireEmptyDiff[gfRule](t, db)

	s, err := orm.SchemaOf[gfSnippet]()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ix := range s.Indexes {
		names = append(names, ix.Name)
	}
	for _, want := range []string{"idx_alb_snippets_name", "idx_alb_snippets_email", "idx_alb_snippets_host", "idx_alb_snippets_deleted_at", "idx_cv_file", "idx_a_b", "idx_prio"} {
		if !slices.Contains(names, want) {
			t.Errorf("index names %q lack gorm's %q", names, want)
		}
	}
}

// TestGormFixtureSoftDelete: turning on soft delete builds nothing at startup
// (gorm's deleted_at index is adopted), and Diff reports the three full unique
// indexes a fresh soft-delete table would have as partial.
func TestGormFixtureSoftDelete(t *testing.T) {
	useGormNaming(t)
	db := openGormFixture(t)
	migrateTwiceUnchanged(t, db, gfSoftSnippet{})
	ch, err := orm.Diff[gfSoftSnippet](context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Added)+len(ch.Removed)+len(ch.Changed)+len(ch.AddedIndexes)+len(ch.RemovedIndexes) != 0 {
		t.Errorf("Diff reports more than the superseded unique indexes: %+v", ch)
	}
	var cols []string
	for _, c := range ch.ChangedIndexes {
		cols = append(cols, strings.Join(c.Model.Columns, ","))
	}
	slices.Sort(cols)
	if want := []string{"a,b", "email", "name"}; !slices.Equal(cols, want) {
		t.Errorf("ChangedIndexes columns = %q, want %q", cols, want)
	}
}

// TestGormFixturePortedModels: the models the porter writes for the gorm
// source, read under the default naming, migrate the gorm database without
// DDL and with an empty Diff, although soft delete is on: the porter gives the unique
// indexes includedeleted, so gorm's full ones match. The porter's output is checked to carry exactly
// these tags.
func TestGormFixturePortedModels(t *testing.T) {
	out, _, err := gen.PortSource([]byte(gormFixtureSource))
	if err != nil {
		t.Fatal(err)
	}
	ported := strings.Join(strings.Fields(string(out)), " ")
	for _, want := range []string{
		`func (ALBSnippet) TableName() string { return "alb_snippets" }`,
		`func (HAProxyHTTPSRule) TableName() string { return "ha_proxy_http_s_rules" }`,
	} {
		if !strings.Contains(ported, want) {
			t.Errorf("ported source lacks %q\n%s", want, out)
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[gfPortedSnippet](), reflect.TypeFor[gfPortedRule]()} {
		for f := range typ.Fields() {
			switch f.Name {
			case "ID", "CreatedAt", "UpdatedAt", "DeletedAt":
				continue // gorm.Model's fields, which the porter reports rather than writes
			}
			tag, _ := f.Tag.Lookup("orm")
			typeName := f.Type.Name()
			if f.Type == reflect.TypeFor[gfPortedSnippet]() {
				typeName = "ALBSnippet"
			}
			want := f.Name + ` ` + typeName + " `orm:\"" + tag + "\"`"
			if !strings.Contains(ported, want) {
				t.Errorf("ported source lacks %q\n%s", want, out)
			}
		}
	}

	db := openGormFixture(t)
	migrateTwiceUnchanged(t, db, gfPortedSnippet{}, gfPortedRule{})
	requireEmptyDiff[gfPortedSnippet](t, db)
	requireEmptyDiff[gfPortedRule](t, db)
}

// TestGormFixtureAdoptedUnderNewName: a model renamed away from gorm's table
// adopts it with its rows; the indexes the renamed table carries (named after
// the old table) satisfy the model's indexes, so none is duplicated, and the
// foreign key pointing at the old table follows the rename.
func TestGormFixtureAdoptedUnderNewName(t *testing.T) {
	useGormNaming(t)
	db := openGormFixture(t)
	ctx := context.Background()
	if err := orm.AutoMigrate[gfRenamedSnippet](ctx, db); err != nil {
		t.Fatal(err)
	}
	if n, err := orm.NewRepo[gfRenamedSnippet](db).Count(ctx); err != nil || n != 1 {
		t.Fatalf("rows in the adopted table = %d, %v; want 1", n, err)
	}
	live, err := orm.IntrospectIndexes(ctx, db, "snippets")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 7 { // gorm's six indexes plus the unique constraint's
		var names []string
		for _, ix := range live {
			names = append(names, ix.Name)
		}
		t.Errorf("snippets has %d indexes %q after adoption, want gorm's 7 and no duplicates", len(live), names)
	}
	migrateTwiceUnchanged(t, db, gfRenamedSnippet{})
	requireEmptyDiff[gfRenamedSnippet](t, db)

	rows, err := db.QueryContext(ctx, `SELECT "table" FROM pragma_foreign_key_list('ha_proxy_http_s_rules')`)
	if err != nil {
		t.Fatal(err)
	}
	var ref string
	for rows.Next() {
		if err := rows.Scan(&ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	if ref != "snippets" {
		t.Errorf("ha_proxy_http_s_rules references %q after adoption, want snippets", ref)
	}
}

// gfNativeRenamed reads gorm's table under the default naming without column
// names, so its TLSMode resolves to tlsmode next to gorm's tls_mode.
type gfNativeRenamed struct {
	ID      uint
	Name    string
	TLSMode string
}

func (gfNativeRenamed) TableName() string            { return "snippets" }
func (gfNativeRenamed) PreviousTableNames() []string { return []string{"alb_snippets"} }

// TestGormFixtureAdoptionRefusesNamingCollision: an adoption whose table
// AutoMigrate could not sync afterwards (a column under the other naming) is
// refused before the rename, leaving gorm's table where it was.
func TestGormFixtureAdoptionRefusesNamingCollision(t *testing.T) {
	db := openGormFixture(t)
	before := sqliteObjects(t, db)
	err := orm.AutoMigrate[gfNativeRenamed](context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), `cannot adopt "alb_snippets"`) || !strings.Contains(err.Error(), "tls_mode") {
		t.Fatalf("AutoMigrate error = %v, want the adoption refused over tlsmode/tls_mode", err)
	}
	if after := sqliteObjects(t, db); !slices.Equal(before, after) {
		t.Errorf("the refused adoption changed the schema:\nbefore %q\nafter  %q", before, after)
	}
}
