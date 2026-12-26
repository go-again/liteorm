package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type ekWriter struct {
	ID   string `orm:"id,size:20"`
	Name string `orm:"name,size:20"`
}

type ekOrigin struct {
	ID   int64
	Site ekSite `orm:"embedded,embeddedprefix:site_"`
}

type ekSite struct {
	ID   int64
	Host string `orm:"host,size:20"`
}

// ekArticle has a key of its own beside the four IDs of the structs it embeds.
type ekArticle struct {
	ID      int64     `orm:"id,omitzero"`
	Title   string    `orm:"title,size:20"`
	Writer  ekWriter  `orm:"embedded,embeddedprefix:writer_"`
	Editor  *ekWriter `orm:"embedded,embeddedprefix:editor_"`
	Origin  ekOrigin  `orm:"embedded,embeddedprefix:origin_"`
	Remarks []ekRemark
}

type ekRemark struct {
	ID          int64
	EkArticleID int64
	EkArticle   *ekArticle
}

// TestKeyBesideEmbeddedID: the ID of a struct embedded with a prefix is a column like any
// other in a model that has a key, so the database still counts that key, and every
// statement that finds a row by it uses it alone.
func TestKeyBesideEmbeddedID(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ek_remark", "ek_article")
			t.Cleanup(func() { dropTables(t, b.db, "ek_remark", "ek_article") })
			for range 2 {
				if err := orm.AutoMigrateAll(ctx, b.db, []any{ekArticle{}, ekRemark{}}); err != nil {
					t.Fatal(err)
				}
			}
			if diff, err := orm.Diff[ekArticle](ctx, b.db); err != nil || !diff.Empty() {
				t.Errorf("Diff = %+v, %v; want none", diff, err)
			}
			articles := orm.NewRepo[ekArticle](b.db)
			first := ekArticle{Title: "one", Writer: ekWriter{ID: "ann"}, Origin: ekOrigin{ID: 7, Site: ekSite{ID: 8, Host: "h"}}}
			if err := articles.Create(ctx, &first); err != nil {
				t.Fatal(err)
			}
			second := ekArticle{Title: "two", Writer: ekWriter{ID: "ann"}, Editor: &ekWriter{ID: "eve"}}
			if err := query.NewRepo[ekArticle](b.db).Insert(ctx, &second); err != nil {
				t.Fatal(err)
			}
			if first.ID == 0 || second.ID == 0 || first.ID == second.ID {
				t.Fatalf("keys %d and %d; want two generated ones", first.ID, second.ID)
			}
			// The embedded IDs change, and the row stays the same one.
			first.Writer.ID, first.Origin.ID, first.Origin.Site.ID = "bob", 17, 18
			if err := articles.Update(ctx, &first); err != nil {
				t.Fatal(err)
			}
			first.Writer.ID, first.Title = "cat", "saved"
			if err := articles.Save(ctx, &first); err != nil {
				t.Fatal(err)
			}
			first.Writer.ID, first.Title = "dan", "upserted"
			if err := articles.Upsert(ctx, &first, query.OnConflict("id")); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ekRemark](b.db).Create(ctx, &ekRemark{EkArticleID: first.ID}); err != nil {
				t.Fatal(err)
			}
			got, err := articles.Preload("Remarks.EkArticle").Get(ctx, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != "upserted" || got.Writer.ID != "dan" || got.Origin.ID != 17 || got.Origin.Site.ID != 18 || got.Origin.Site.Host != "h" ||
				len(got.Remarks) != 1 || got.Remarks[0].EkArticle == nil || got.Remarks[0].EkArticle.Title != "upserted" {
				t.Errorf("read %+v", got)
			}
			if err := articles.Delete(ctx, &second); err != nil {
				t.Fatal(err)
			}
			if n, err := articles.Count(ctx); err != nil || n != 1 {
				t.Errorf("%d rows are left, %v; want 1", n, err)
			}
		})
	}
}

// ekKeyed is ekKept without the tag that keeps the writer in the key.
type ekKeyed struct {
	ID     int64
	Writer ekWriter `orm:"embedded,embeddedprefix:writer_"`
}

type ekKept struct {
	ID     int64
	Writer ekKeyWriter `orm:"embedded,embeddedprefix:writer_"`
}

type ekKeyWriter struct {
	ID   string `orm:"id,pk,size:20"`
	Name string `orm:"name,size:20"`
}

func (ekKeyed) TableName() string { return "ek_kept" }

// TestTableKeyedByEmbeddedID: a table whose primary key includes such an ID can hold a
// value of the model's key in several rows, so nothing is migrated or compared, and the tag
// that keeps the ID in the key is the way to go on.
func TestTableKeyedByEmbeddedID(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ek_kept")
			t.Cleanup(func() { dropTables(t, b.db, "ek_kept") })
			for range 2 {
				if err := orm.AutoMigrate[ekKept](ctx, b.db); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []string{"a", "b"} {
				if err := orm.NewRepo[ekKept](b.db).Create(ctx, &ekKept{ID: 1, Writer: ekKeyWriter{ID: id}}); err != nil {
					t.Fatal(err)
				}
			}
			const want = `includes "writer_id"`
			if err := orm.AutoMigrate[ekKeyed](ctx, b.db); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("AutoMigrate = %v; want an error with %s", err, want)
			}
			if _, err := orm.Diff[ekKeyed](ctx, b.db); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Diff = %v; want an error with %s", err, want)
			}
		})
	}
}
