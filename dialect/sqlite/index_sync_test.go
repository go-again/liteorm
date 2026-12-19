package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	sqlite "liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// gormSnippetDDL is the schema gorm's AutoMigrate (sqlite driver) creates for
// the gormSnippet / gormRule models below: `unique` is a table constraint,
// unnamed indexes are idx_<table>_<column>, shared names are composite indexes
// ordered by priority, and the embedded gorm.Model's DeletedAt is indexed.
var gormSnippetDDL = []string{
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

// gormSnippet spells out gorm.Model's fields (ID, CreatedAt, UpdatedAt and an
// indexed DeletedAt) next to every index tag shape gorm models use.
type gormSnippet struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index"`
	Name      string       `gorm:"uniqueIndex"`
	Email     string       `gorm:"unique"`
	TLSMode   string       `gorm:"column:tls_mode;not null;default:''"`
	Host      string       `gorm:"index"`
	FileType  string       `gorm:"index:idx_cv_file"`
	FileName  string       `gorm:"index:idx_cv_file"`
	A         string       `gorm:"uniqueIndex:idx_a_b"`
	B         string       `gorm:"uniqueIndex:idx_a_b"`
	P1        string       `gorm:"index:idx_prio,priority:2"`
	P2        string       `gorm:"index:idx_prio,priority:1"`
}

func (gormSnippet) TableName() string { return "alb_snippets" }

// gormSnippetSoft is gormSnippet with DeletedAt marked as the soft-delete column.
type gormSnippetSoft struct {
	ID        uint `gorm:"primarykey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt sql.NullTime `gorm:"index;softDelete"`
	Name      string       `gorm:"uniqueIndex"`
	Email     string       `gorm:"unique"`
	TLSMode   string       `gorm:"column:tls_mode;not null;default:''"`
	Host      string       `gorm:"index"`
	FileType  string       `gorm:"index:idx_cv_file"`
	FileName  string       `gorm:"index:idx_cv_file"`
	A         string       `gorm:"uniqueIndex:idx_a_b"`
	B         string       `gorm:"uniqueIndex:idx_a_b"`
	P1        string       `gorm:"index:idx_prio,priority:2"`
	P2        string       `gorm:"index:idx_prio,priority:1"`
}

func (gormSnippetSoft) TableName() string { return "alb_snippets" }

type gormRule struct {
	ID           uint   `gorm:"primarykey"`
	ALBSnippetID uint   `gorm:"column:alb_snippet_id"`
	APIKey       string `gorm:"column:api_key;index"`
}

func (gormRule) TableName() string { return "ha_proxy_http_s_rules" }

func openIndexDB(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "idx.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func execAll(t *testing.T, db *liteorm.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.ExecContext(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// indexSQLs returns every index on table (including constraint autoindexes),
// keyed by name, with its stored CREATE statement ("" for an autoindex).
func indexSQLs(t *testing.T, db *liteorm.DB, table string) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT name, COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND tbl_name = ?", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, s string
		if err := rows.Scan(&n, &s); err != nil {
			t.Fatal(err)
		}
		out[n] = s
	}
	return out
}

// migrateTwice runs AutoMigrate twice, returning the table's indexes before and
// after the first run, and fails if the second run changes them.
func migrateTwice[T any](t *testing.T, db *liteorm.DB, table string) (before, after map[string]string) {
	t.Helper()
	ctx := context.Background()
	before = indexSQLs(t, db, table)
	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	after = indexSQLs(t, db, table)
	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatalf("second AutoMigrate: %v", err)
	}
	if again := indexSQLs(t, db, table); !maps.Equal(again, after) {
		t.Fatalf("re-running AutoMigrate changed the indexes: %v -> %v", after, again)
	}
	return before, after
}

func changedModelNames(ch orm.Changes) []string {
	var out []string
	for _, c := range ch.ChangedIndexes {
		out = append(out, c.Model.Name)
	}
	slices.Sort(out)
	return out
}

func TestIndexSyncGormDatabase(t *testing.T) {
	ctx := context.Background()
	t.Run("plain", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, gormSnippetDDL...)
		before, after := migrateTwice[gormSnippet](t, db, "alb_snippets")
		if len(after) != len(before) {
			t.Errorf("AutoMigrate added indexes: before %v, after %v", before, after)
		}
		rb, ra := migrateTwice[gormRule](t, db, "ha_proxy_http_s_rules")
		if len(ra) != len(rb) {
			t.Errorf("AutoMigrate added indexes on rules: before %v, after %v", rb, ra)
		}
		ch, err := orm.Diff[gormSnippet](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.AddedIndexes) != 0 || len(ch.ChangedIndexes) != 0 {
			t.Errorf("index drift on a gorm database: added %+v, changed %+v", ch.AddedIndexes, ch.ChangedIndexes)
		}
	})
	t.Run("soft delete", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, gormSnippetDDL...)
		before, after := migrateTwice[gormSnippetSoft](t, db, "alb_snippets")
		if len(after) != len(before) {
			t.Errorf("AutoMigrate added indexes: before %v, after %v", before, after)
		}
		ch, err := orm.Diff[gormSnippetSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.AddedIndexes) != 0 {
			t.Errorf("added indexes = %+v, want none (the soft-delete index matches idx_alb_snippets_deleted_at)", ch.AddedIndexes)
		}
		if got, want := changedModelNames(ch), []string{"idx_a_b", "ux_alb_snippets_email", "ux_alb_snippets_name"}; !slices.Equal(got, want) {
			t.Errorf("changed indexes = %v, want %v (full vs partial unique)", got, want)
		}
		for _, c := range ch.ChangedIndexes {
			if c.Live.Where != "" || !c.Model.LiveRowsOnly {
				t.Errorf("change %+v: want a full live index superseded by a live-rows model index", c)
			}
		}
		up, _, err := orm.GenerateMigration[gormSnippetSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`DROP INDEX "idx_alb_snippets_name";`,
			`CREATE UNIQUE INDEX "ux_alb_snippets_name" ON "alb_snippets" ("name") WHERE "deleted_at" IS NULL;`,
			`DROP INDEX "idx_a_b";`,
			`CREATE UNIQUE INDEX "idx_a_b" ON "alb_snippets" ("a", "b") WHERE "deleted_at" IS NULL;`,
			`-- the UNIQUE table constraint behind sqlite_autoindex_alb_snippets_1 cannot be dropped in place`,
		} {
			if !strings.Contains(up, want) {
				t.Errorf("up SQL lacks %q:\n%s", want, up)
			}
		}
	})
}

type cvFixed struct {
	ID       int64
	FileType string `gorm:"not null;index:idx_cv_file"`
	FileName string `gorm:"not null;index:idx_cv_file"`
}

func (cvFixed) TableName() string { return "config_versions" }

func TestIndexSharedName(t *testing.T) {
	ctx := context.Background()
	t.Run("fresh", func(t *testing.T) {
		db := openIndexDB(t)
		_, after := migrateTwice[cvFixed](t, db, "config_versions")
		if got := after["idx_cv_file"]; got != `CREATE INDEX "idx_cv_file" ON "config_versions" ("file_type", "file_name")` {
			t.Errorf("idx_cv_file = %q (all: %v)", got, after)
		}
	})
	t.Run("leftover single-column index", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db,
			`CREATE TABLE config_versions (id INTEGER PRIMARY KEY AUTOINCREMENT, file_type TEXT NOT NULL, file_name TEXT NOT NULL)`,
			`CREATE INDEX idx_cv_file ON config_versions (file_type)`)
		before, after := migrateTwice[cvFixed](t, db, "config_versions")
		if len(after) != len(before) || after["idx_cv_file"] != before["idx_cv_file"] {
			t.Errorf("AutoMigrate changed indexes: %v -> %v", before, after)
		}
		ch, err := orm.Diff[cvFixed](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "idx_cv_file" || len(ch.AddedIndexes) != 0 {
			t.Fatalf("drift = added %+v, changed %+v", ch.AddedIndexes, ch.ChangedIndexes)
		}
		up, down, err := orm.GenerateMigration[cvFixed](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		wantUp := "DROP INDEX \"idx_cv_file\";\nCREATE INDEX \"idx_cv_file\" ON \"config_versions\" (\"file_type\", \"file_name\");"
		wantDown := "DROP INDEX \"idx_cv_file\";\nCREATE INDEX \"idx_cv_file\" ON \"config_versions\" (\"file_type\");"
		if up != wantUp || down != wantDown {
			t.Fatalf("up =\n%s\ndown =\n%s", up, down)
		}
		// Applying the up SQL converges the database; the down SQL restores it.
		execAll(t, db, strings.Split(up, "\n")...)
		if ch, _ := orm.Diff[cvFixed](ctx, db); !ch.Empty() {
			t.Errorf("after applying up: %+v", ch)
		}
		execAll(t, db, strings.Split(down, "\n")...)
		if got := indexSQLs(t, db, "config_versions")["idx_cv_file"]; !strings.HasSuffix(got, `("file_type")`) {
			t.Errorf("after down: idx_cv_file = %q", got)
		}
	})
}

type clashModel struct {
	ID int64
	A  string `gorm:"index:idx_x"`
	B  string `gorm:"uniqueIndex:idx_x"`
}

func (clashModel) TableName() string { return "clash_models" }

type badOptionModel struct {
	ID int64
	A  string `gorm:"index:idx_a,expression:lower(a)"`
}

func (badOptionModel) TableName() string { return "bad_option_models" }

func TestIndexResolutionErrorRunsNoDDL(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	if err := orm.AutoMigrate[clashModel](ctx, db); err == nil || !strings.Contains(err.Error(), "idx_x") {
		t.Errorf("unique/non-unique clash: err = %v", err)
	}
	if err := orm.AutoMigrate[badOptionModel](ctx, db); err == nil || !strings.Contains(err.Error(), "expression") {
		t.Errorf("unsupported option: err = %v", err)
	}
	tables, err := orm.IntrospectTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 0 {
		t.Errorf("tables created despite a resolution error: %v", tables)
	}
}

type itemUnique struct {
	ID   int64
	Name string `orm:"name,unique"`
}

func (itemUnique) TableName() string { return "item" }

type itemIndexed struct {
	ID int64
	X  string `orm:"x,index"`
}

func (itemIndexed) TableName() string { return "item" }

type itemSoft struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Name      string       `orm:"name,unique"`
}

func (itemSoft) TableName() string { return "item" }

type itemPair struct {
	ID int64
	A  string `orm:"a,index:idx_pair:1"`
	B  string `orm:"b,index:idx_pair:2"`
}

func (itemPair) TableName() string { return "item" }

func TestIndexSyncMatchesByDefinition(t *testing.T) {
	ctx := context.Background()
	t.Run("gorm unique constraint", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, "CREATE TABLE `item` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text,CONSTRAINT `uni_item_name` UNIQUE (`name`))")
		before, after := migrateTwice[itemUnique](t, db, "item")
		if len(after) != len(before) {
			t.Errorf("AutoMigrate added an index next to the UNIQUE constraint: %v", after)
		}
	})
	t.Run("differently named unique index", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, `CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`, `CREATE UNIQUE INDEX idx_item_name ON item(name)`)
		_, after := migrateTwice[itemUnique](t, db, "item")
		if len(after) != 1 || after["idx_item_name"] == "" {
			t.Errorf("indexes = %v, want only idx_item_name", after)
		}
	})
	t.Run("differently named plain index", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, `CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, x TEXT)`, `CREATE INDEX idx_item_x ON item(x)`)
		_, after := migrateTwice[itemIndexed](t, db, "item")
		if len(after) != 1 {
			t.Errorf("indexes = %v, want only idx_item_x", after)
		}
	})
	t.Run("full unique vs partial unique", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db,
			`CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, deleted_at datetime, name text)`,
			`CREATE UNIQUE INDEX idx_item_name ON item(name)`)
		_, after := migrateTwice[itemSoft](t, db, "item")
		onName := 0
		for _, s := range after {
			if strings.Contains(s, `(name)`) || strings.Contains(s, `("name")`) {
				onName++
			}
		}
		if onName != 1 {
			t.Errorf("indexes on item(name) = %d, want 1: %v", onName, after)
		}
		if after["ix_item_deleted_at"] == "" {
			t.Errorf("soft-delete column index missing: %v", after)
		}
		ch, err := orm.Diff[itemSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "idx_item_name" || ch.ChangedIndexes[0].Model.Name != "ux_item_name" {
			t.Fatalf("changed = %+v", ch.ChangedIndexes)
		}
		up, down, err := orm.GenerateMigration[itemSoft](ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		wantUp := "DROP INDEX \"idx_item_name\";\nCREATE UNIQUE INDEX \"ux_item_name\" ON \"item\" (\"name\") WHERE \"deleted_at\" IS NULL;"
		wantDown := "DROP INDEX \"ux_item_name\";\nCREATE UNIQUE INDEX \"idx_item_name\" ON \"item\" (\"name\");"
		if up != wantUp || down != wantDown {
			t.Errorf("up =\n%s\ndown =\n%s", up, down)
		}
		execAll(t, db, strings.Split(up, "\n")...)
		if ch, _ := orm.Diff[itemSoft](ctx, db); len(ch.ChangedIndexes) != 0 || len(ch.AddedIndexes) != 0 {
			t.Errorf("after applying up: %+v", ch)
		}
	})
	t.Run("different column order", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db, `CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, a TEXT, b TEXT)`, `CREATE INDEX idx_ba ON item(b, a)`)
		_, after := migrateTwice[itemPair](t, db, "item")
		if after["idx_pair"] != `CREATE INDEX "idx_pair" ON "item" ("a", "b")` {
			t.Errorf("indexes = %v, want idx_pair (a, b) created", after)
		}
	})
	t.Run("soft-delete index fresh", func(t *testing.T) {
		db := openIndexDB(t)
		_, after := migrateTwice[itemSoft](t, db, "item")
		if after["ix_item_deleted_at"] != `CREATE INDEX "ix_item_deleted_at" ON "item" ("deleted_at")` {
			t.Errorf("indexes = %v", after)
		}
	})
	t.Run("soft-delete index adopted", func(t *testing.T) {
		db := openIndexDB(t)
		execAll(t, db,
			`CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, deleted_at datetime, name text)`,
			`CREATE UNIQUE INDEX ux_item_name ON item(name) WHERE deleted_at IS NULL`,
			`CREATE INDEX idx_item_deleted_at ON item(deleted_at)`)
		before, after := migrateTwice[itemSoft](t, db, "item")
		if len(after) != len(before) {
			t.Errorf("AutoMigrate added indexes: %v -> %v", before, after)
		}
		if ch, _ := orm.Diff[itemSoft](ctx, db); !ch.Empty() {
			t.Errorf("drift = %+v", ch)
		}
	})
}

func TestIntrospectIndexDefinitionsSQLite(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, gormSnippetDDL...)
	execAll(t, db, "CREATE UNIQUE INDEX ux_live ON alb_snippets (host)\n\tWHERE\n deleted_at IS NULL")
	got, err := orm.IntrospectIndexDefinitions(ctx, db, "alb_snippets")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]orm.IndexInfo{}
	for _, ix := range got {
		byName[ix.Name] = ix
	}
	if ix := byName["idx_prio"]; !slices.Equal(ix.Columns, []string{"p2", "p1"}) || ix.Unique {
		t.Errorf("idx_prio = %+v", ix)
	}
	if ix := byName["sqlite_autoindex_alb_snippets_1"]; !ix.Unique || !ix.Constraint || !slices.Equal(ix.Columns, []string{"email"}) {
		t.Errorf("constraint autoindex = %+v", ix)
	}
	if ix := byName["ux_live"]; ix.Where != "deleted_at IS NULL" {
		t.Errorf("ux_live where = %q", ix.Where)
	}
	if len(got) != 8 {
		t.Errorf("indexes = %+v, want 8 (no primary key)", got)
	}
}

// namesOnlyDialect exposes only column and index-name introspection, like a
// third-party dialect without index-definition introspection.
type namesOnlyDialect struct{ dialect.Dialect }

func (n namesOnlyDialect) ColumnsQuery(t string) string {
	return n.Dialect.(dialect.Introspector).ColumnsQuery(t)
}

func (n namesOnlyDialect) IndexesQuery(t string) string {
	return n.Dialect.(dialect.IndexIntrospector).IndexesQuery(t)
}

type namesOnlySession struct{ liteorm.Session }

func (s namesOnlySession) Dialect() dialect.Dialect { return namesOnlyDialect{s.Session.Dialect()} }

func TestIndexSyncFallsBackToNames(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, `CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, x TEXT)`, `CREATE INDEX idx_item_x ON item(x)`)
	sess := namesOnlySession{db}
	for range 2 {
		if err := orm.AutoMigrate[itemIndexed](ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	if got := indexSQLs(t, db, "item"); len(got) != 2 || got["ix_item_x"] == "" {
		t.Errorf("name matching should create ix_item_x once next to idx_item_x: %v", got)
	}
	ch, err := orm.Diff[itemIndexed](ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.AddedIndexes) != 0 || len(ch.ChangedIndexes) != 0 {
		t.Errorf("drift = %+v", ch)
	}
}

type statusIndexed struct {
	ID     int64
	Status string `orm:"status,index"`
}

func (statusIndexed) TableName() string { return "status_items" }

type statusWithActive struct {
	ID     int64
	Status string `gorm:"index;index:idx_st_active,where:status = 'active'"`
}

func (statusWithActive) TableName() string { return "status_items" }

// A live index the model still declares is never a supersede candidate for
// another model index on the same column, so a new partial index next to it is
// created and nothing is reported for dropping.
func TestIndexSyncExactMatchIsNotSuperseded(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	if err := orm.AutoMigrate[statusIndexed](ctx, db); err != nil {
		t.Fatal(err)
	}
	_, after := migrateTwice[statusWithActive](t, db, "status_items")
	if after["ix_status_items_status"] == "" || after["idx_st_active"] != `CREATE INDEX "idx_st_active" ON "status_items" ("status") WHERE status = 'active'` {
		t.Fatalf("indexes = %v, want ix_status_items_status kept and idx_st_active created", after)
	}
	ch, err := orm.Diff[statusWithActive](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.AddedIndexes) != 0 || len(ch.ChangedIndexes) != 0 {
		t.Errorf("drift = added %+v, changed %+v", ch.AddedIndexes, ch.ChangedIndexes)
	}
	up, _, err := orm.GenerateMigration[statusWithActive](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(up, "DROP") {
		t.Errorf("up SQL drops an index the model declares:\n%s", up)
	}
}

type emailTwice struct {
	ID        int64
	Email     string       `gorm:"unique;uniqueIndex:idx_email2"`
	DeletedAt sql.NullTime `gorm:"softDelete"`
}

func (emailTwice) TableName() string { return "email_items" }

// Two model indexes with the same shape claim one live index at most once: the
// first supersedes the full unique constraint, the second is created.
func TestIndexSyncLiveIndexClaimedOnce(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, "CREATE TABLE `email_items` (`id` integer PRIMARY KEY AUTOINCREMENT,`email` text,`deleted_at` datetime,CONSTRAINT `uni_email_items_email` UNIQUE (`email`))")
	_, after := migrateTwice[emailTwice](t, db, "email_items")
	if after["idx_email2"] == "" {
		t.Errorf("idx_email2 was not created: %v", after)
	}
	ch, err := orm.Diff[emailTwice](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.ChangedIndexes) != 1 {
		t.Fatalf("changed = %+v, want the constraint superseded once", ch.ChangedIndexes)
	}
	up, _, err := orm.GenerateMigration[emailTwice](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(up, "sqlite_autoindex_email_items_1"); n != 1 {
		t.Errorf("the constraint index is dropped %d times, want once:\n%s", n, up)
	}
}

type spacedPredicate struct {
	ID     int64
	Status string `gorm:"index:idx_sp_new,where:status <> 'ab'"`
}

func (spacedPredicate) TableName() string { return "sp_items" }

// Spaces inside a string literal are part of the predicate: a live index that
// differs only there is superseded, not an exact match.
func TestIndexSyncPredicateLiteralSpaces(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, `CREATE TABLE sp_items (id INTEGER PRIMARY KEY AUTOINCREMENT, status TEXT)`,
		`CREATE INDEX idx_sp_old ON sp_items (status) WHERE status <> 'a b'`)
	migrateTwice[spacedPredicate](t, db, "sp_items")
	ch, err := orm.Diff[spacedPredicate](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "idx_sp_old" {
		t.Errorf("changed = %+v, want idx_sp_old superseded (its literal differs)", ch.ChangedIndexes)
	}
}

type pairUnique struct {
	ID      int64
	A       string `gorm:"uniqueIndex:idx_pair_ab"`
	B       string `gorm:"uniqueIndex:idx_pair_ab"`
	OwnerID int64  `gorm:"column:owner_id"`
}

func (pairUnique) TableName() string { return "oldab" }

// Live indexes no model index matches are reported, and offered only as
// commented drops: an upgraded database whose per-column unique indexes are
// stricter than the model's composite one is visible in the diff.
func TestIndexSyncReportsUnmatchedLiveIndexes(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db,
		`CREATE TABLE oldab (id INTEGER PRIMARY KEY AUTOINCREMENT, a TEXT, b TEXT, owner_id INTEGER REFERENCES owners(id))`,
		`CREATE UNIQUE INDEX ux_oldab_a ON oldab (a)`,
		`CREATE UNIQUE INDEX ux_oldab_b ON oldab (b)`,
		`CREATE INDEX idx_oldab_owner ON oldab (owner_id)`, // backs a foreign key: not reported
		`CREATE INDEX idx_oldab_lower ON oldab (lower(a))`) // expression index: not reported
	_, after := migrateTwice[pairUnique](t, db, "oldab")
	if after["idx_pair_ab"] == "" {
		t.Fatalf("idx_pair_ab not created: %v", after)
	}
	ch, err := orm.Diff[pairUnique](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range ch.RemovedIndexes {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"ux_oldab_a", "ux_oldab_b"}) || ch.Empty() {
		t.Fatalf("removed = %v (empty %v), want ux_oldab_a and ux_oldab_b", names, ch.Empty())
	}
	up, down, err := orm.GenerateMigration[pairUnique](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want := "-- destructive (review before applying): DROP INDEX \"ux_oldab_a\";\n-- destructive (review before applying): DROP INDEX \"ux_oldab_b\";"
	if up != want {
		t.Errorf("up =\n%s\nwant\n%s", up, want)
	}
	if !strings.Contains(down, `-- if dropped, restore with: CREATE UNIQUE INDEX "ux_oldab_a" ON "oldab" ("a");`) {
		t.Errorf("down =\n%s", down)
	}
}

type lowerUnique struct {
	ID   int64
	Name string `orm:"name,uniqueindex:ux_lower_name"`
}

func (lowerUnique) TableName() string { return "lower_items" }

// An expression index can't be compared by definition: it is matched by name
// and never reported as drift.
func TestIndexSyncExpressionIndexMatchedByName(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, `CREATE TABLE lower_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT)`,
		`CREATE UNIQUE INDEX ux_lower_name ON lower_items (lower(name))`)
	before, after := migrateTwice[lowerUnique](t, db, "lower_items")
	if !maps.Equal(before, after) {
		t.Errorf("AutoMigrate changed indexes: %v -> %v", before, after)
	}
	if ch, err := orm.Diff[lowerUnique](ctx, db); err != nil || !ch.Empty() {
		t.Errorf("drift = %+v, %v", ch, err)
	}
}

// A leftover single-column index under the name the model gives a composite
// index, with a plain index on the first column declared too. Field and tag
// order vary across the variants.
type cvLeftoverA struct {
	ID       int64
	FileType string `gorm:"not null;index;index:idx_cv_file"`
	FileName string `gorm:"not null;index:idx_cv_file"`
}

func (cvLeftoverA) TableName() string { return "cv_leftover" }

type cvLeftoverB struct {
	ID       int64
	FileName string `gorm:"not null;index:idx_cv_file,priority:20"`
	FileType string `gorm:"not null;index:idx_cv_file;index"`
}

func (cvLeftoverB) TableName() string { return "cv_leftover" }

// Two unique indexes on one column, only the named one live.
type emailUniqueA struct {
	ID    int64
	Email string `gorm:"unique;uniqueIndex:idx_email2"`
}

func (emailUniqueA) TableName() string { return "email_unique" }

type emailUniqueB struct {
	ID    int64
	Email string `gorm:"uniqueIndex:idx_email2;unique"`
}

func (emailUniqueB) TableName() string { return "email_unique" }

// A live index named after one model index with another's definition.
type nameSwapA struct {
	ID int64
	X  string `gorm:"index:idx_a"`
	Y  string `gorm:"index:idx_b"`
}

func (nameSwapA) TableName() string { return "name_swap" }

type nameSwapB struct {
	ID int64
	Y  string `gorm:"index:idx_b"`
	X  string `gorm:"index:idx_a"`
}

func (nameSwapB) TableName() string { return "name_swap" }

// checkClaims sets up a table with setup, then checks that AutoMigrate runs
// cleanly (twice) and that Diff reports exactly the wanted added and changed
// model indexes.
func checkClaims[T any](t *testing.T, setup []string, wantAdded, wantChanged []string) {
	t.Helper()
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, setup...)
	ch, err := orm.Diff[T](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var added []string
	for _, ix := range ch.AddedIndexes {
		added = append(added, ix.Name)
	}
	slices.Sort(added)
	if !slices.Equal(added, wantAdded) || !slices.Equal(changedModelNames(ch), wantChanged) {
		t.Errorf("added %v, changed %v; want added %v, changed %v", added, changedModelNames(ch), wantAdded, wantChanged)
	}
	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatalf("second AutoMigrate: %v", err)
	}
	up, _, err := orm.GenerateMigration[T](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range wantAdded {
		if strings.Contains(up, "INDEX \""+name+"\"") {
			t.Errorf("after AutoMigrate the migration still creates %s:\n%s", name, up)
		}
	}
}

// A model index never takes a live index named after another model index, and
// nothing is created under a name a live index holds — whatever the field and
// tag order.
func TestIndexSyncNeverCreatesOverLiveName(t *testing.T) {
	leftover := []string{
		`CREATE TABLE cv_leftover (id INTEGER PRIMARY KEY AUTOINCREMENT, file_type TEXT NOT NULL, file_name TEXT NOT NULL)`,
		`CREATE INDEX idx_cv_file ON cv_leftover (file_type)`,
	}
	t.Run("leftover/A", func(t *testing.T) {
		checkClaims[cvLeftoverA](t, leftover, []string{"ix_cv_leftover_file_type"}, []string{"idx_cv_file"})
	})
	t.Run("leftover/B", func(t *testing.T) {
		checkClaims[cvLeftoverB](t, leftover, []string{"ix_cv_leftover_file_type"}, []string{"idx_cv_file"})
	})
	email := []string{
		`CREATE TABLE email_unique (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT)`,
		`CREATE UNIQUE INDEX idx_email2 ON email_unique (email)`,
	}
	t.Run("email/A", func(t *testing.T) {
		checkClaims[emailUniqueA](t, email, []string{"ux_email_unique_email"}, nil)
	})
	t.Run("email/B", func(t *testing.T) {
		checkClaims[emailUniqueB](t, email, []string{"ux_email_unique_email"}, nil)
	})
	swap := []string{
		`CREATE TABLE name_swap (id INTEGER PRIMARY KEY AUTOINCREMENT, x TEXT, y TEXT)`,
		`CREATE INDEX idx_b ON name_swap (x)`,
	}
	t.Run("swap/A", func(t *testing.T) {
		checkClaims[nameSwapA](t, swap, []string{"idx_a"}, []string{"idx_b"})
	})
	t.Run("swap/B", func(t *testing.T) {
		checkClaims[nameSwapB](t, swap, []string{"idx_a"}, []string{"idx_b"})
	})
}

// noForeignKeysSession fails every foreign-key query, so a test can tell
// whether a step reads foreign keys.
type noForeignKeysSession struct{ liteorm.Session }

func (s noForeignKeysSession) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if strings.Contains(query, "foreign_key_list") {
		return nil, errors.New("foreign-key query refused")
	}
	return s.Session.QueryContext(ctx, query, args...)
}

// AutoMigrate never reads foreign keys, even next to a live index no model
// index claims: only Diff and GenerateMigration decide which unclaimed indexes
// to report, and only they need the foreign-key columns.
func TestAutoMigrateReadsNoForeignKeys(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, `CREATE TABLE item (id INTEGER PRIMARY KEY AUTOINCREMENT, x TEXT)`,
		`CREATE INDEX idx_item_x ON item (x)`, `CREATE INDEX idx_item_leftover ON item (x, id)`)
	sess := noForeignKeysSession{db}
	for range 2 {
		if err := orm.AutoMigrate[itemIndexed](ctx, sess); err != nil {
			t.Fatalf("AutoMigrate: %v", err)
		}
	}
	if _, err := orm.Diff[itemIndexed](ctx, sess); err == nil {
		t.Error("Diff should read the foreign keys to classify idx_item_leftover")
	}
	ch, err := orm.Diff[itemIndexed](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.RemovedIndexes) != 1 || ch.RemovedIndexes[0].Name != "idx_item_leftover" {
		t.Errorf("removed = %+v, want idx_item_leftover", ch.RemovedIndexes)
	}
}

type pairOnly struct {
	ID int64
	A  string `gorm:"uniqueIndex:idx_po_ab"`
	B  string `gorm:"uniqueIndex:idx_po_ab"`
}

func (pairOnly) TableName() string { return "po_items" }

// The down script's note for an unmatched index no statement can restore (a
// SQLite UNIQUE table constraint) reads as a note, not as a statement.
func TestGenerateMigrationRestoreNoteForConstraint(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db, `CREATE TABLE po_items (id INTEGER PRIMARY KEY AUTOINCREMENT, a TEXT, b TEXT, CONSTRAINT uni_po_a UNIQUE (a))`)
	_, down, err := orm.GenerateMigration[pairOnly](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-- if dropped: restore the UNIQUE table constraint behind sqlite_autoindex_po_items_1 by rebuilding po_items"; !strings.Contains(down, want) {
		t.Errorf("down script lacks %q:\n%s", want, down)
	}
	if strings.Contains(down, "restore with: restore") {
		t.Errorf("down script reads as a statement:\n%s", down)
	}
}
