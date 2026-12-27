package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
)

type psAuthor struct {
	ID    int64
	Name  string
	Books []*psBook `orm:"fk:author_id"`
}

type psBook struct {
	ID       int64
	AuthorID int64 `orm:"author_id"`
	Title    string
	Tags     []*psTag `orm:"m2m:ps_book_tags"`
}

type psTag struct {
	ID    int64
	Name  string
	Books []*psBook `orm:"m2m:ps_book_tags"`
}

func (psAuthor) TableName() string { return "ps_authors" }
func (psBook) TableName() string   { return "ps_books" }
func (psTag) TableName() string    { return "ps_tags" }

// TestLoadPointerSlices: a relation field that is a slice of pointers loads like one
// of values, along a path too, and a row two parents share is a copy for each.
func TestLoadPointerSlices(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				execAll(t, b.db, "DROP TABLE IF EXISTS ps_book_tags", "DROP TABLE IF EXISTS ps_books", "DROP TABLE IF EXISTS ps_tags", "DROP TABLE IF EXISTS ps_authors")
			}
			drop()
			t.Cleanup(drop)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(orm.AutoMigrate[psAuthor](ctx, b.db))
			must(orm.AutoMigrate[psBook](ctx, b.db))
			must(orm.AutoMigrate[psTag](ctx, b.db))
			author, tag := &psAuthor{Name: "a"}, &psTag{Name: "t"}
			must(orm.NewRepo[psAuthor](b.db).Create(ctx, author))
			must(orm.NewRepo[psTag](b.db).Create(ctx, tag))
			for _, title := range []string{"one", "two"} {
				book := &psBook{AuthorID: author.ID, Title: title}
				must(orm.NewRepo[psBook](b.db).Create(ctx, book))
				must(orm.Attach(ctx, b.db, book, "Tags", tag))
			}

			authors := []psAuthor{*author}
			must(orm.LoadPath(ctx, b.db, authors, "Books.Tags", orm.LoadIncludeDeleted()))
			books := authors[0].Books
			if len(books) != 2 || books[0].Title != "one" || books[1].Title != "two" {
				t.Fatalf("books = %+v", books)
			}
			for _, book := range books {
				if len(book.Tags) != 1 || book.Tags[0].Name != "t" {
					t.Errorf("tags of %q = %+v", book.Title, book.Tags)
				}
			}
			if books[0].Tags[0] == books[1].Tags[0] {
				t.Error("two books share one tag struct")
			}
			tags := []psTag{*tag}
			must(orm.Load[psTag, psBook](ctx, b.db, tags, "Books"))
			if len(tags[0].Books) != 2 {
				t.Errorf("books of the tag = %+v", tags[0].Books)
			}
		})
	}
}
