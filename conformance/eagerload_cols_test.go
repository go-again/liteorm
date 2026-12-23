package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// The eager-load column scenarios: Load and LoadPath select the columns a read
// of the target fills, for every relation kind. Each target table has a
// column its model does not map (extra) and a write-only field (secret); a
// load names neither, and still fills every readable field.

type ElcAuthor struct {
	ID    int64
	Name  string    `orm:"name,size:64"`
	Posts []ElcPost `orm:"fk:author_id"`
	Bio   *ElcBio   `orm:"fk:author_id"`
	Toys  []ElcToy  `orm:"polymorphic:Owner"`
	Tags  []ElcTag  `orm:"many2many:elc_author_tags"`
}

func (ElcAuthor) TableName() string { return "elc_authors" }

type ElcPost struct {
	ID       int64
	AuthorID int64  `orm:"author_id"`
	Title    string `orm:"title,size:64"`
	Secret   string `orm:"secret,writeonly,size:64"`
}

func (ElcPost) TableName() string { return "elc_posts" }

type ElcBio struct {
	ID       int64
	AuthorID int64  `orm:"author_id"`
	Text     string `orm:"text,size:64"`
	Secret   string `orm:"secret,writeonly,size:64"`
}

func (ElcBio) TableName() string { return "elc_bios" }

type ElcToy struct {
	ID        int64
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type,size:64"`
	Label     string `orm:"label,size:64"`
	Secret    string `orm:"secret,writeonly,size:64"`
}

func (ElcToy) TableName() string { return "elc_toys" }

type ElcTag struct {
	ID     int64
	Name   string `orm:"name,size:64"`
	Secret string `orm:"secret,writeonly,size:64"`
}

func (ElcTag) TableName() string { return "elc_tags" }

// ElcComment belongs to an ElcPost.
type ElcComment struct {
	ID     int64
	PostID int64    `orm:"post_id"`
	Body   string   `orm:"body,size:64"`
	Post   *ElcPost `orm:"fk:post_id"`
}

func (ElcComment) TableName() string { return "elc_comments" }

// elcTargets are the tables a load reads, each given an unmapped extra column.
var elcTargets = []string{"elc_posts", "elc_bios", "elc_toys", "elc_tags"}

// selectLog records the SELECT statements a database runs.
type selectLog struct {
	mu    sync.Mutex
	stmts []string
}

func (l *selectLog) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(ev.SQL)), "SELECT") {
		l.mu.Lock()
		l.stmts = append(l.stmts, ev.SQL)
		l.mu.Unlock()
	}
	return ctx
}

func (*selectLog) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// take returns the statements recorded since the last take.
func (l *selectLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.stmts
	l.stmts = nil
	return out
}

func TestEagerLoadColumnsSQLite(t *testing.T) {
	log := &selectLog{}
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "eagerload.db"), liteorm.WithObserver(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	eagerLoadColumnScenarios(t, db, log)
}

func TestEagerLoadColumnsPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres eager-load column scenarios")
	}
	log := &selectLog{}
	db, err := postgres.Open(context.Background(), dsn, liteorm.WithObserver(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	eagerLoadColumnScenarios(t, db, log)
}

func TestEagerLoadColumnsMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL eager-load column scenarios")
	}
	log := &selectLog{}
	db, err := mysql.Open(context.Background(), dsn, liteorm.WithObserver(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	eagerLoadColumnScenarios(t, db, log)
}

func TestEagerLoadColumnsMariaDB(t *testing.T) {
	log := &selectLog{}
	eagerLoadColumnScenarios(t, openMariaDB(t, liteorm.WithObserver(log)), log)
}

func TestEagerLoadColumnsMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server eager-load column scenarios")
	}
	log := &selectLog{}
	db, err := mssql.Open(context.Background(), dsn, liteorm.WithObserver(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	eagerLoadColumnScenarios(t, db, log)
}

func eagerLoadColumnScenarios(t *testing.T, db *liteorm.DB, log *selectLog) {
	ctx := context.Background()
	tables := []string{"elc_comments", "elc_author_tags", "elc_posts", "elc_bios", "elc_toys", "elc_tags", "elc_authors"}
	dropTables(t, db, tables...)
	t.Cleanup(func() { dropTables(t, db, tables...) })
	if err := orm.AutoMigrateAll(ctx, db, []any{ElcAuthor{}, ElcPost{}, ElcBio{}, ElcToy{}, ElcTag{}, ElcComment{}}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	for _, tbl := range elcTargets {
		if _, err := db.ExecContext(ctx, "ALTER TABLE "+tbl+" ADD extra INTEGER"); err != nil {
			t.Fatal(err)
		}
	}

	author := ElcAuthor{Name: "ann"}
	elcCreate(t, db, &author)
	post := ElcPost{AuthorID: author.ID, Title: "hello", Secret: "s1"}
	elcCreate(t, db, &post)
	elcCreate(t, db, &ElcBio{AuthorID: author.ID, Text: "bio", Secret: "s2"})
	elcCreate(t, db, &ElcToy{OwnerID: author.ID, OwnerType: "elc_authors", Label: "car", Secret: "s3"})
	tag := ElcTag{Name: "go", Secret: "s4"}
	elcCreate(t, db, &tag)
	comment := ElcComment{PostID: post.ID, Body: "nice"}
	elcCreate(t, db, &comment)
	if err := orm.Attach(ctx, db, "Tags", &author, &tag); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range elcTargets {
		if _, err := db.ExecContext(ctx, "UPDATE "+tbl+" SET extra = 1"); err != nil {
			t.Fatal(err)
		}
	}

	// checkSelects fails if a load statement reads a whole row, the unmapped
	// column or the write-only one.
	checkSelects := func(t *testing.T, want int) {
		t.Helper()
		stmts := log.take()
		if len(stmts) != want {
			t.Fatalf("load ran %d SELECTs, want %d: %q", len(stmts), want, stmts)
		}
		for _, q := range stmts {
			if strings.Contains(q, "*") || strings.Contains(q, "extra") || strings.Contains(q, "secret") {
				t.Errorf("load reads a column it does not fill: %s", q)
			}
		}
	}

	t.Run("HasManyHasOnePolymorphicManyToMany", func(t *testing.T) {
		authors := []ElcAuthor{{ID: author.ID}}
		log.take()
		if err := orm.Load[ElcAuthor, ElcPost](ctx, db, authors, "Posts"); err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[ElcAuthor, ElcBio](ctx, db, authors, "Bio"); err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[ElcAuthor, ElcToy](ctx, db, authors, "Toys"); err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[ElcAuthor, ElcTag](ctx, db, authors, "Tags"); err != nil {
			t.Fatal(err)
		}
		checkSelects(t, 4)
		a := authors[0]
		if len(a.Posts) != 1 || a.Posts[0] != (ElcPost{ID: post.ID, AuthorID: author.ID, Title: "hello"}) {
			t.Errorf("Posts = %+v", a.Posts)
		}
		if a.Bio == nil || a.Bio.ID == 0 || a.Bio.AuthorID != author.ID || a.Bio.Text != "bio" || a.Bio.Secret != "" {
			t.Errorf("Bio = %+v", a.Bio)
		}
		if len(a.Toys) != 1 || a.Toys[0].ID == 0 || a.Toys[0].OwnerID != author.ID || a.Toys[0].OwnerType != "elc_authors" || a.Toys[0].Label != "car" || a.Toys[0].Secret != "" {
			t.Errorf("Toys = %+v", a.Toys)
		}
		if len(a.Tags) != 1 || a.Tags[0] != (ElcTag{ID: tag.ID, Name: "go"}) {
			t.Errorf("Tags = %+v", a.Tags)
		}
	})

	t.Run("BelongsToThroughLoadPath", func(t *testing.T) {
		comments := []ElcComment{comment}
		log.take()
		if err := orm.LoadPath(ctx, db, comments, "Post"); err != nil {
			t.Fatal(err)
		}
		checkSelects(t, 1)
		if p := comments[0].Post; p == nil || *p != (ElcPost{ID: post.ID, AuthorID: author.ID, Title: "hello"}) {
			t.Errorf("Post = %+v", p)
		}
	})
}

func elcCreate[T any](t *testing.T, db *liteorm.DB, v *T) {
	t.Helper()
	if err := orm.NewRepo[T](db).Create(context.Background(), v); err != nil {
		t.Fatal(err)
	}
}
