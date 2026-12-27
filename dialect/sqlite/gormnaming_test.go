package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

func openTemp(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "naming.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func columnNames(t *testing.T, db *liteorm.DB, table string) []string {
	t.Helper()
	cols, err := orm.IntrospectColumnTypes(context.Background(), db, table)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cols {
		out = append(out, c.Name)
	}
	return out
}

func useNaming(t *testing.T, s orm.NamingStrategy) {
	t.Helper()
	orm.UseNamingStrategy(s)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
}

// Listener is a GORM model: its tags are GORM's, and GORM named its columns
// tls_mode and lb_policy.
type Listener struct {
	ID       uint
	TLSMode  string `gorm:"not null;default:''"`
	LBPolicy string `gorm:"not null;default:''"`
}

// listenerDDL is the table as GORM writes it on SQLite.
const listenerDDL = "CREATE TABLE `listener` (`id` integer PRIMARY KEY AUTOINCREMENT,`tls_mode` text NOT NULL DEFAULT \"\",`lb_policy` text NOT NULL DEFAULT \"\")"

func TestGormTaggedModelOpensGormTable(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	mustExec(t, db, listenerDDL)
	mustExec(t, db, "INSERT INTO `listener` (`tls_mode`, `lb_policy`) VALUES ('auto', 'rr')")

	if err := orm.AutoMigrate[Listener](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got, want := columnNames(t, db, "listener"), []string{"id", "tls_mode", "lb_policy"}; !slices.Equal(got, want) {
		t.Fatalf("columns after AutoMigrate = %v, want %v (no column added)", got, want)
	}
	rows, err := orm.NewRepo[Listener](db).Find(ctx)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(rows) != 1 || rows[0].TLSMode != "auto" || rows[0].LBPolicy != "rr" {
		t.Fatalf("Find = %+v, want one row with TLSMode auto, LBPolicy rr", rows)
	}
	// The query front-end resolves the same columns.
	got, err := query.Select[Listener](db).All(ctx)
	if err != nil || len(got) != 1 || got[0].TLSMode != "auto" {
		t.Fatalf("query.Select = %+v, %v", got, err)
	}
}

// NativeListener is an untagged model: native naming gives tlsmode.
type NativeListener struct {
	ID      uint
	TLSMode string
	Extra   string
}

func (NativeListener) TableName() string { return "listener" }

func TestAutoMigrateRefusesNamingVariantColumn(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	mustExec(t, db, listenerDDL)
	before := columnNames(t, db, "listener")

	err := orm.AutoMigrate[NativeListener](ctx, db)
	if err == nil || !strings.Contains(err.Error(), `field TLSMode resolves to column "tlsmode", but the table has "tls_mode"`) {
		t.Fatalf("AutoMigrate error = %v, want a naming collision for TLSMode", err)
	}
	if after := columnNames(t, db, "listener"); !slices.Equal(after, before) {
		t.Fatalf("columns changed from %v to %v; no DDL may run on a collision", before, after)
	}

	up, down, err := orm.GenerateMigration[NativeListener](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(up, `ADD COLUMN "tlsmode"`) || !strings.Contains(up, "-- naming collision (not added)") || !strings.Contains(up, `ADD COLUMN "extra"`) {
		t.Errorf("GenerateMigration up =\n%s\nwant the collision as a comment and extra added", up)
	}
	if strings.Contains(down, "tlsmode") {
		t.Errorf("GenerateMigration down drops a column it never added:\n%s", down)
	}
}

// GormStrategyListener is untagged; under GormNaming it resolves to tls_mode.
type GormStrategyListener struct {
	ID      uint
	TLSMode string
}

func (GormStrategyListener) TableName() string { return "legacy_listener" }

func TestAutoMigrateRefusesNamingVariantColumnUnderGormNaming(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	useNaming(t, orm.GormNaming)
	mustExec(t, db, `CREATE TABLE legacy_listener (id INTEGER PRIMARY KEY AUTOINCREMENT, tlsmode TEXT)`)

	err := orm.AutoMigrate[GormStrategyListener](ctx, db)
	if err == nil || !strings.Contains(err.Error(), `field TLSMode resolves to column "tls_mode", but the table has "tlsmode"`) {
		t.Fatalf("AutoMigrate error = %v, want a naming collision for TLSMode", err)
	}
	if got := columnNames(t, db, "legacy_listener"); !slices.Equal(got, []string{"id", "tlsmode"}) {
		t.Fatalf("columns = %v, want unchanged", got)
	}
}

// GormModel mirrors the fields GORM's gorm.Model embeds.
type GormModel struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index"`
}

// ALBSnippet and HAProxyHTTPSRule carry exactly the tags their GORM originals
// needed; Rules is a has-many, which adds no column.
type ALBSnippet struct {
	GormModel
	Name     string `gorm:"uniqueIndex"`
	Email    string `gorm:"unique"`
	TLSMode  string `gorm:"not null;default:''"`
	Host     string `gorm:"index"`
	FileType string `gorm:"index:idx_cv_file"`
	FileName string `gorm:"index:idx_cv_file"`
	A        string `gorm:"uniqueIndex:idx_a_b"`
	B        string `gorm:"uniqueIndex:idx_a_b"`
	P1       string `gorm:"index:idx_prio,priority:2"`
	P2       string `gorm:"index:idx_prio,priority:1"`
	Rules    []HAProxyHTTPSRule
}

type HAProxyHTTPSRule struct {
	ID           uint
	ALBSnippetID uint
	ALBSnippet   ALBSnippet
	APIKey       string `gorm:"index"`
}

// gormFixtureDDL is the schema GORM creates for ALBSnippet and HAProxyHTTPSRule
// on SQLite.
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
}

// loadGormFixture creates the GORM fixture schema, with its tables renamed to
// snippets and rules, and the rows GORM would have written.
func loadGormFixture(t *testing.T, db *liteorm.DB, snippets, rules string) {
	t.Helper()
	for _, s := range gormFixtureDDL {
		s = strings.ReplaceAll(s, "`alb_snippets`", "`"+snippets+"`")
		s = strings.ReplaceAll(s, "`ha_proxy_http_s_rules`", "`"+rules+"`")
		mustExec(t, db, s)
	}
	// GORM writes every column, zero values included.
	mustExec(t, db, "INSERT INTO `"+snippets+"` (`created_at`,`updated_at`,`name`,`email`,`tls_mode`,`host`,`file_type`,`file_name`,`a`,`b`,`p1`,`p2`) VALUES ('2026-01-02 03:04:05','2026-01-02 03:04:05','edge','e@x.io','strict','','','','','','','')")
	mustExec(t, db, "INSERT INTO `"+rules+"` (`alb_snippet_id`, `api_key`) VALUES (1, 'k1'), (1, 'k2')")
}

// TestGormRelationsOnAcronymTypes loads a belongs-to and a has-many between
// acronym-prefixed GORM models, unchanged, under GormNaming: tables, columns and
// keys all resolve to the names GORM created.
func TestGormRelationsOnAcronymTypes(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	useNaming(t, orm.GormNaming)
	loadGormFixture(t, db, "alb_snippets", "ha_proxy_http_s_rules")

	rs, err := orm.SchemaOf[HAProxyHTTPSRule]()
	if err != nil {
		t.Fatal(err)
	}
	if rs.Table != "ha_proxy_http_s_rules" {
		t.Fatalf("table = %q", rs.Table)
	}
	if rel := rs.Relations["ALBSnippet"]; rel == nil || rel.Kind != orm.RelBelongsTo || rel.OwnerKey != "alb_snippet_id" {
		t.Fatalf("ALBSnippet relation = %+v, want belongs-to on alb_snippet_id", rel)
	}

	rules, err := orm.NewRepo[HAProxyHTTPSRule](db).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[HAProxyHTTPSRule, ALBSnippet](ctx, db, rules, "ALBSnippet"); err != nil {
		t.Fatalf("Load belongs-to: %v", err)
	}
	if len(rules) != 2 || rules[0].APIKey != "k1" || rules[0].ALBSnippet.TLSMode != "strict" {
		t.Fatalf("rules = %+v, want two rules with their snippet loaded", rules)
	}

	snippets, err := orm.NewRepo[ALBSnippet](db).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[ALBSnippet, HAProxyHTTPSRule](ctx, db, snippets, "Rules"); err != nil {
		t.Fatalf("Load has-many: %v", err)
	}
	if len(snippets) != 1 || len(snippets[0].Rules) != 2 {
		t.Fatalf("snippets = %+v, want one snippet with two rules", snippets)
	}
}

// TestUnportedGormModelUnderNativeNaming: under the default strategy only fields
// that carry a gorm tag get GORM's names. HAProxyHTTPSRule's untagged
// ALBSnippetID resolves to albsnippet_id, so migrating it against GORM's table
// (alb_snippet_id) is refused instead of adding an empty duplicate column.
func TestUnportedGormModelUnderNativeNaming(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	loadGormFixture(t, db, "albsnippet", "haproxy_httpsrule")
	before := columnNames(t, db, "haproxy_httpsrule")

	err := orm.AutoMigrate[HAProxyHTTPSRule](ctx, db)
	if err == nil || !strings.Contains(err.Error(), `field ALBSnippetID resolves to column "albsnippet_id", but the table has "alb_snippet_id"`) {
		t.Fatalf("AutoMigrate error = %v, want a naming collision for ALBSnippetID", err)
	}
	if after := columnNames(t, db, "haproxy_httpsrule"); !slices.Equal(after, before) {
		t.Fatalf("columns changed from %v to %v", before, after)
	}
	// The gorm-tagged fields of the same models already read GORM's columns.
	snippets, err := orm.NewRepo[ALBSnippet](db).Find(ctx)
	if err != nil || len(snippets) != 1 || snippets[0].TLSMode != "strict" {
		t.Fatalf("snippets = %+v, %v", snippets, err)
	}
}

type flagFirstTag struct {
	ID   uint   `orm:"pk,autoincrement"`
	Name string `orm:"name"`
}

type valueFirstTag struct {
	ID   int64
	Body string `orm:"type:text"`
}

type typeNamedColumn struct {
	ID    int64  `orm:"id,pk,autoincrement"`
	Type  string `orm:"type"`
	Index int    `orm:"column:index,notnull"`
}

func TestTagShapeValidationRunsNoDDL(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)

	err := orm.AutoMigrate[flagFirstTag](ctx, db)
	if err == nil || !strings.Contains(err.Error(), `field ID: the first orm tag token is the column name; did you mean orm:"id,pk,autoincrement"?`) {
		t.Fatalf("AutoMigrate error = %v, want the tag-shape error", err)
	}
	if err := orm.AutoMigrate[valueFirstTag](ctx, db); err == nil || !strings.Contains(err.Error(), `did you mean orm:"body,type:text"?`) {
		t.Fatalf("AutoMigrate error = %v, want the tag-shape error", err)
	}
	// The query front-end refuses the same model before running anything.
	if _, err := query.Select[flagFirstTag](db).All(ctx); err == nil || !strings.Contains(err.Error(), "the first orm tag token is the column name") {
		t.Fatalf("query.Select error = %v, want the tag-shape error", err)
	}
	if err := query.NewRepo[flagFirstTag](db).Insert(ctx, &flagFirstTag{Name: "x"}); err == nil {
		t.Fatal("query Repo.Insert should fail on a misshaped tag")
	}
	tables, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 0 {
		t.Fatalf("tables = %v, want none created", tables)
	}

	// A column named like a value option, and one named like a flag through the
	// column: form, both work.
	if err := orm.AutoMigrate[typeNamedColumn](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got := columnNames(t, db, "type_named_column"); !slices.Equal(got, []string{"id", "type", "index"}) {
		t.Fatalf("columns = %v", got)
	}
	repo := orm.NewRepo[typeNamedColumn](db)
	v := typeNamedColumn{Type: "a", Index: 3}
	if err := repo.Create(ctx, &v); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, v.ID)
	if err != nil || got.Type != "a" || got.Index != 3 {
		t.Fatalf("Get = %+v, %v", got, err)
	}
}

// ClaimedVariant maps TLSMode natively (tlsmode) and keeps the old column under
// its own field: tls_mode is claimed by Legacy, so adding tlsmode is not a
// naming collision.
type ClaimedVariant struct {
	ID      uint
	TLSMode string
	Legacy  string `orm:"tls_mode"`
}

func (ClaimedVariant) TableName() string { return "listener" }

func TestNamingVariantClaimedByAnotherFieldIsNoCollision(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	mustExec(t, db, listenerDDL)

	up, _, err := orm.GenerateMigration[ClaimedVariant](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(up, "naming collision") || !strings.Contains(up, `ADD COLUMN "tlsmode"`) {
		t.Errorf("GenerateMigration up =\n%s\nwant a plain ADD COLUMN tlsmode", up)
	}
	if err := orm.AutoMigrate[ClaimedVariant](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got := columnNames(t, db, "listener"); !slices.Equal(got, []string{"id", "tls_mode", "lb_policy", "tlsmode"}) {
		t.Fatalf("columns = %v, want tlsmode added", got)
	}
}

// SwitchListener is untagged: tlsmode natively, tls_mode under GormNaming.
type SwitchListener struct {
	ID      uint
	TLSMode string
}

func (SwitchListener) TableName() string { return "listener" }

// TestQueryFollowsNamingSwitch: the query front-end's column caches must not
// keep serving the names derived before a strategy switch.
func TestQueryFollowsNamingSwitch(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	mustExec(t, db, listenerDDL)
	mustExec(t, db, "INSERT INTO `listener` (`tls_mode`, `lb_policy`) VALUES ('auto', 'rr')")

	// Natively the model reads tlsmode, which this table lacks.
	if _, err := query.Select[SwitchListener](db).All(ctx); err == nil {
		t.Fatal("native read of tlsmode should fail against tls_mode")
	}
	if _, err := query.Select[SwitchListener](db).Filter(query.Col[string]("tls_mode").Eq("auto")).All(ctx); err == nil {
		t.Fatal("tls_mode is not a native column of the model")
	}

	useNaming(t, orm.GormNaming)
	got, err := query.Select[SwitchListener](db).Filter(query.Col[string]("tls_mode").Eq("auto")).All(ctx)
	if err != nil || len(got) != 1 || got[0].TLSMode != "auto" {
		t.Fatalf("after switching to GormNaming: %+v, %v", got, err)
	}
}
