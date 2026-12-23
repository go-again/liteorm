package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The gorm tag scenarios: read and write permissions, a named check, an
// escaped ';' in a tag value, and an unexported embedded base struct, each
// migrated and run on every backend.

// GtPerm carries one field per gorm permission form. Its defaults show which
// columns a write leaves to the database.
type GtPerm struct {
	ID         int64
	Code       string `gorm:"size:32;uniqueIndex"`
	CreateOnly string `gorm:"<-:create;size:32;default:'c0'"`
	UpdateOnly string `gorm:"<-:update;size:32;default:'u0'"`
	ReadOnly   string `gorm:"->;size:32;default:'a\\;b'"`
	NoRead     string `gorm:"->:false;<-;size:32;default:'n0'"`
}

func (GtPerm) TableName() string { return "gt_perms" }

// GtPermRaw maps the same table with every column readable and writable.
type GtPermRaw struct {
	ID         int64
	Code       string
	CreateOnly string
	UpdateOnly string
	ReadOnly   string
	NoRead     string
}

func (GtPermRaw) TableName() string { return "gt_perms" }

// GtCheck declares a gorm named check.
type GtCheck struct {
	ID    int64
	Price int64 `gorm:"check:gt_positive_price,price > 0"`
}

func (GtCheck) TableName() string { return "gt_checks" }

// GtAssigned has an integer key the caller assigns.
type GtAssigned struct {
	ID   int64  `gorm:"primaryKey;autoIncrement:false"`
	Name string `gorm:"size:32;not null:false"`
}

func (GtAssigned) TableName() string { return "gt_assigned" }

// GtText has text columns with no length limit, in each tag.
type GtText struct {
	ID   int64
	Body string `gorm:"size:max"`
	Note string `orm:"note,size:max"`
}

func (GtText) TableName() string { return "gt_texts" }

type gtBase struct {
	ID        int64
	CreatedAt time.Time
}

// GtEmbed embeds an unexported base struct, whose fields are its columns.
type GtEmbed struct {
	gtBase
	Name string `gorm:"size:32"`
}

func (GtEmbed) TableName() string { return "gt_embeds" }

var gormTagTables = []string{"gt_perms", "gt_checks", "gt_embeds", "gt_assigned", "gt_texts"}

func TestGormTagsSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "gormtags.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gormTagScenarios(t, db)
}

func TestGormTagsPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres gorm tag scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gormTagScenarios(t, db)
}

func TestGormTagsMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL gorm tag scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gormTagScenarios(t, db)
}

func TestGormTagsMariaDB(t *testing.T) {
	gormTagScenarios(t, openMariaDB(t))
}

func TestGormTagsMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server gorm tag scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	gormTagScenarios(t, db)
}

func gormTagScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range gormTagTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{GtPerm{}, GtCheck{}, GtEmbed{}, GtAssigned{}, GtText{}}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("Permissions", func(t *testing.T) { gormPermissions(t, db) })
	t.Run("NamedCheck", func(t *testing.T) { gormNamedCheck(t, db) })
	t.Run("UnexportedEmbed", func(t *testing.T) { gormUnexportedEmbed(t, db) })
	t.Run("AssignedKey", func(t *testing.T) { gormAssignedKey(t, db) })
	t.Run("UnboundedText", func(t *testing.T) { gormUnboundedText(t, db) })
}

func rawPerm(t *testing.T, db *liteorm.DB, code string) GtPermRaw {
	t.Helper()
	got, err := query.Select[GtPermRaw](db).Filter(query.Col[string]("code").Eq(code)).First(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func gormPermissions(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[GtPerm](db)
	v := &GtPerm{Code: "a", CreateOnly: "c1", UpdateOnly: "u1", ReadOnly: "r1", NoRead: "n1"}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatalf("create: %v", err)
	}
	want := GtPermRaw{ID: v.ID, Code: "a", CreateOnly: "c1", UpdateOnly: "u0", ReadOnly: "a;b", NoRead: "n1"}
	if got := rawPerm(t, db, "a"); got != want {
		t.Errorf("after Create the row = %+v, want %+v", got, want)
	}
	got, err := repo.Get(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CreateOnly != "c1" || got.UpdateOnly != "u0" || got.ReadOnly != "a;b" || got.NoRead != "" {
		t.Errorf("Get = %+v, want the unreadable NoRead left empty", got)
	}

	upd := &GtPerm{ID: v.ID, Code: "a", CreateOnly: "c2", UpdateOnly: "u2", ReadOnly: "r2", NoRead: "n2"}
	if err := repo.Update(ctx, upd); err != nil {
		t.Fatalf("update: %v", err)
	}
	want = GtPermRaw{ID: v.ID, Code: "a", CreateOnly: "c1", UpdateOnly: "u2", ReadOnly: "a;b", NoRead: "n2"}
	if got := rawPerm(t, db, "a"); got != want {
		t.Errorf("after Update the row = %+v, want %+v", got, want)
	}

	// An upsert's update leaves a create-only column alone.
	up := &GtPerm{Code: "a", CreateOnly: "c3", UpdateOnly: "u3", NoRead: "n3"}
	if err := repo.Upsert(ctx, up, query.OnConflict("code")); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	want = GtPermRaw{ID: v.ID, Code: "a", CreateOnly: "c1", UpdateOnly: "u2", ReadOnly: "a;b", NoRead: "n3"}
	if got := rawPerm(t, db, "a"); got != want {
		t.Errorf("after Upsert the row = %+v, want %+v", got, want)
	}
}

func gormNamedCheck(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[GtCheck](db)
	if err := repo.Create(ctx, &GtCheck{Price: 5}); err != nil {
		t.Fatalf("create a passing row: %v", err)
	}
	if err := repo.Create(ctx, &GtCheck{Price: -1}); err == nil {
		t.Error("a row failing the check was inserted")
	}
}

func gormUnexportedEmbed(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[GtEmbed](db)
	when := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	v := &GtEmbed{gtBase: gtBase{CreatedAt: when}, Name: "e"}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatalf("create: %v", err)
	}
	if v.ID == 0 {
		t.Fatal("the generated key was not read back into the embedded ID")
	}
	got, err := repo.First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != v.ID || got.Name != "e" || !got.CreatedAt.Equal(when) {
		t.Errorf("First = %+v, want %+v", got, *v)
	}
}

// gormAssignedKey: autoIncrement:false keeps the key the caller set.
func gormAssignedKey(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[GtAssigned](db)
	v := &GtAssigned{ID: 42, Name: "x"}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatalf("create: %v", err)
	}
	if v.ID != 42 {
		t.Errorf("Create set ID to %d, want it left at 42", v.ID)
	}
	if got, err := repo.Get(ctx, 42); err != nil || got.Name != "x" {
		t.Errorf("Get(42) = %+v, %v", got, err)
	}
}

// gormUnboundedText: size:max holds text longer than any sized column, and the
// migrated table shows no difference from the model.
func gormUnboundedText(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[GtText](db)
	long := strings.Repeat("x", 100_000)
	v := &GtText{Body: long, Note: long}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got, err := repo.Get(ctx, v.ID); err != nil || got.Body != long || got.Note != long {
		t.Errorf("Get = %d and %d bytes, %v; want %d in both", len(got.Body), len(got.Note), err, len(long))
	}
	diff, err := orm.Diff[GtText](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !diff.Empty() {
		t.Errorf("Diff = %+v, want no changes", diff)
	}
}
