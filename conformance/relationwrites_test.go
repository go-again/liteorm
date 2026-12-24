package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type rwcPost struct {
	ID       int64
	Title    string       `orm:"title,size:40,uniqueindex:ux_rwc_title"`
	AuthorID int64        `orm:"author_id"`
	Author   *rwcAuthor   `orm:"fk:author_id"`
	Comments []rwcComment `orm:"fk:post_id"`
}

type rwcAuthor struct {
	ID   int64
	Name string
}

type rwcComment struct {
	ID     int64
	PostID int64 `orm:"post_id"`
	Body   string
}

func (rwcPost) TableName() string    { return "rwc_posts" }
func (rwcAuthor) TableName() string  { return "rwc_authors" }
func (rwcComment) TableName() string { return "rwc_comments" }

// TestInsertWithRelations: an insert whose relation fields hold rows it would not
// write fails and leaves no row, on a batch's other elements either; with the field
// omitted, or the belongs-to key set, the row is written.
func TestInsertWithRelations(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"rwc_comments", "rwc_posts", "rwc_authors"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{rwcAuthor{}, rwcPost{}, rwcComment{}}); err != nil {
				t.Fatal(err)
			}
			posts := orm.NewRepo[rwcPost](db)
			withComments := func(title string) *rwcPost {
				return &rwcPost{Title: title, Comments: []rwcComment{{Body: "first"}}}
			}
			oc := query.OnConflict("title").DoUpdate("author_id")
			for verb, err := range map[string]error{
				"Create":          posts.Create(ctx, withComments("a")),
				"belongs-to":      posts.Create(ctx, &rwcPost{Title: "a", Author: &rwcAuthor{Name: "Ada"}}),
				"Save":            posts.Save(ctx, withComments("a")),
				"Upsert":          posts.Upsert(ctx, withComments("a"), oc),
				"CreateInBatches": posts.CreateInBatches(ctx, []*rwcPost{{Title: "b"}, withComments("a")}, 1),
				"UpsertInBatches": posts.UpsertInBatches(ctx, []*rwcPost{{Title: "b"}, withComments("a")}, oc, 1),
			} {
				if err == nil || !strings.Contains(err.Error(), "leave the field out with Omit(") {
					t.Errorf("%s: err = %v", verb, err)
				} else if works := verb != "belongs-to"; strings.Contains(err.Error(), "CreateWithRelations") != works {
					t.Errorf("%s: err = %v; want it to name CreateWithRelations: %v", verb, err, works)
				}
			}
			if n, err := posts.Count(ctx); err != nil || n != 0 {
				t.Fatalf("%d rows, %v; want none", n, err)
			}

			ada := rwcAuthor{Name: "Ada"}
			if err := orm.NewRepo[rwcAuthor](db).Create(ctx, &ada); err != nil {
				t.Fatal(err)
			}
			p := withComments("a")
			p.Author, p.AuthorID = &ada, ada.ID
			if err := posts.Omit("Comments").Create(ctx, p); err != nil {
				t.Fatal(err)
			}
			p.Title = "changed"
			if err := posts.Update(ctx, p); err != nil {
				t.Errorf("Update: %v", err)
			}
			if err := posts.Save(ctx, p); err != nil {
				t.Errorf("Save of an existing row: %v", err)
			}
			if err := posts.Omit("Comments").Upsert(ctx, p, oc); err != nil {
				t.Errorf("Upsert: %v", err)
			}
			got, err := posts.Find(ctx)
			if err != nil || len(got) != 1 || got[0].Title != "changed" || got[0].AuthorID != ada.ID {
				t.Errorf("rows %+v, %v", got, err)
			}

			// The keys of a model without gorm tags are the database's to assign, those of
			// the related rows too.
			graph := &rwcPost{ID: 5000, Title: "graph", AuthorID: ada.ID, Author: &ada, Comments: []rwcComment{{ID: 6000, PostID: 7000}}}
			if err := posts.CreateWithRelations(ctx, graph); err != nil {
				t.Fatal(err)
			}
			comments, err := orm.NewRepo[rwcComment](db).Find(ctx)
			if err != nil || len(comments) != 1 || comments[0] != graph.Comments[0] || comments[0].PostID != graph.ID || graph.ID == 5000 || comments[0].ID == 6000 {
				t.Errorf("comments %+v, %v; structs %+v", comments, err, graph)
			}
		})
	}
}
