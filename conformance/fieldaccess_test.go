package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The field-permission scenarios: a field reads never fill is left out of
// SELECT and RETURNING lists yet stays filterable and pluckable, and query.Repo
// writes leave out the fields whose permissions exclude the write, so a
// readonly column keeps its database default.

// FaDoc has a readonly column with a default, a write-only column, a
// create-only column and an update-only column.
type FaDoc struct {
	ID     int64
	Slug   string  `orm:"slug,unique,size:64"`
	Title  string  `orm:"title,size:64"`
	Views  int     `orm:"views,readonly,default:7"`
	Secret string  `orm:"secret,writeonly,size:64"`
	Born   string  `orm:"born,<-:create,size:64"`
	Edited *string `orm:"edited,<-:update,size:64"`
}

func (FaDoc) TableName() string { return "fa_docs" }

// faRow reads every column of fa_docs.
type faRow struct {
	ID     int64
	Slug   string
	Title  string
	Views  int
	Secret string
	Born   string
	Edited *string
}

func (faRow) TableName() string { return "fa_docs" }

func TestFieldAccessSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "access.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fieldAccessScenarios(t, db)
}

func TestFieldAccessPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres field-permission scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fieldAccessScenarios(t, db)
}

func TestFieldAccessMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL field-permission scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fieldAccessScenarios(t, db)
}

func TestFieldAccessMariaDB(t *testing.T) {
	fieldAccessScenarios(t, openMariaDB(t))
}

func TestFieldAccessMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server field-permission scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fieldAccessScenarios(t, db)
}

func fieldAccessScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS fa_docs"); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[FaDoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("RepoWritesHonourPermissions", func(t *testing.T) { repoWritesHonourPermissions(t, db) })
	t.Run("UnreadableFieldsAreNotSelected", func(t *testing.T) { unreadableFieldsAreNotSelected(t, db) })
}

// faGet reads every column of the row with slug.
func faGet(t *testing.T, db *liteorm.DB, slug string) faRow {
	t.Helper()
	r, err := query.Select[faRow](db).Filter(query.Col[string]("slug").Eq(slug)).First(context.Background())
	if err != nil {
		t.Fatalf("read %q: %v", slug, err)
	}
	return r
}

func repoWritesHonourPermissions(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := query.NewRepo[FaDoc](db)

	v := FaDoc{Slug: "a", Title: "t", Views: 99, Secret: "s", Born: "b", Edited: new("e")}
	if err := repo.Insert(ctx, &v); err != nil {
		t.Fatal(err)
	}
	got := faGet(t, db, "a")
	if got.Views != 7 || got.Secret != "s" || got.Born != "b" || got.Edited != nil || got.Title != "t" {
		t.Errorf("after Insert: %+v, want views 7 (default), secret s, born b, edited NULL", got)
	}

	upd := FaDoc{ID: got.ID, Slug: "a", Title: "t2", Views: 50, Secret: "s2", Born: "b2", Edited: new("e2")}
	if err := repo.Update(ctx, &upd); err != nil {
		t.Fatal(err)
	}
	got = faGet(t, db, "a")
	if got.Views != 7 || got.Secret != "s2" || got.Born != "b" || got.Edited == nil || *got.Edited != "e2" || got.Title != "t2" {
		t.Errorf("after Update: %+v, want views 7, secret s2, born b (create-only), edited e2, title t2", got)
	}

	if err := repo.InsertMany(ctx, []FaDoc{
		{Slug: "m1", Title: "m", Views: 1, Born: "bm", Edited: new("x")},
		{Slug: "m2", Title: "m", Views: 2, Born: "bm", Edited: new("x")},
	}); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"m1", "m2"} {
		if r := faGet(t, db, slug); r.Views != 7 || r.Edited != nil || r.Born != "bm" {
			t.Errorf("after InsertMany %s: %+v, want views 7, edited NULL, born bm", slug, r)
		}
	}

	up := FaDoc{Slug: "a", Title: "t3", Views: 1, Secret: "s3", Born: "b3", Edited: new("e3")}
	if err := repo.Upsert(ctx, &up, query.OnConflict("slug")); err != nil {
		t.Fatal(err)
	}
	got = faGet(t, db, "a")
	if got.Views != 7 || got.Title != "t3" || got.Secret != "s3" || got.Born != "b" || got.Edited == nil || *got.Edited != "e2" {
		t.Errorf("after Upsert: %+v, want views 7, title t3, secret s3, born b, edited e2 (not inserted, so not updated)", got)
	}
	if err := repo.Upsert(ctx, &up, query.OnConflict("slug").DoUpdate("born")); err == nil {
		t.Error("Upsert DoUpdate of a create-only column: want an error")
	}
}

func unreadableFieldsAreNotSelected(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	byTitle := query.Col[string]("title").Eq("t3")

	docs, err := query.Select[FaDoc](db).Filter(byTitle).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Secret != "" || docs[0].Slug != "a" || docs[0].Views != 7 {
		t.Errorf("query read: %+v, want slug a, views 7 and an empty secret", docs)
	}

	bySecret, err := query.Select[FaDoc](db).Filter(query.Col[string]("secret").Eq("s3")).All(ctx)
	if err != nil {
		t.Fatalf("filter on a write-only column: %v", err)
	}
	if len(bySecret) != 1 || bySecret[0].Slug != "a" || bySecret[0].Secret != "" {
		t.Errorf("filter on secret: %+v, want slug a with an empty secret", bySecret)
	}

	secrets, err := query.Pluck(ctx, query.Select[FaDoc](db).Filter(byTitle), query.Col[string]("secret"))
	if err != nil {
		t.Fatalf("Pluck of a write-only column: %v", err)
	}
	if !slices.Equal(secrets, []string{"s3"}) {
		t.Errorf("Pluck(secret) = %v, want [s3]", secrets)
	}

	repo := orm.NewRepo[FaDoc](db)
	first, err := repo.Where("slug = ?", "a").First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Secret != "" || first.Title != "t3" {
		t.Errorf("orm First: %+v, want title t3 and an empty secret", first)
	}
	all, err := repo.Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || slices.ContainsFunc(all, func(d FaDoc) bool { return d.Secret != "" }) {
		t.Errorf("orm Find: %+v, want 3 rows with empty secrets", all)
	}

	feat := db.Dialect().Features()
	if !feat.Has(dialect.FeatReturning) && !feat.Has(dialect.FeatOutput) {
		return
	}
	changed, err := query.Update[FaDoc](db).Set(query.Col[string]("title").To("t4")).Filter(byTitle).Returning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0].Title != "t4" || changed[0].Secret != "" || changed[0].Views != 7 {
		t.Errorf("Update Returning: %+v, want title t4, views 7 and an empty secret", changed)
	}
}
