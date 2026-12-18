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
	if again := indexSQLs(t, db, table); len(again) != len(after) {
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
			`-- SQLite cannot drop the UNIQUE table constraint behind sqlite_autoindex_alb_snippets_1`,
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
