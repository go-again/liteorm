package query_test

import (
	"context"
	"fmt"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

// db is an open database. It comes from a backend's Open, such as
// sqlite.Open(ctx, "app.db") or postgres.Open(ctx, dsn).
var db *liteorm.DB

// Book is a row of the books table. Its fields map to columns by name: Title
// is the column title, AuthorID author_id.
type Book struct {
	ID          int64
	Title       string
	AuthorID    int64
	Price       float64
	PublishedAt time.Time
}

func (Book) TableName() string { return "books" }

// Author is a row of the authors table.
type Author struct {
	ID   int64
	Name string
}

func (Author) TableName() string { return "authors" }

// Select reads typed rows. A column predicate is checked against the model's
// fields before any SQL runs, and its value is always bound, never spliced in.
func ExampleSelect() {
	ctx := context.Background()
	books, err := query.Select[Book](db).
		Filter(
			query.Col[float64]("price").Lt(30),
			query.Col[string]("title").HasPrefix("The "),
		).
		OrderBy(query.Desc(query.Col[time.Time]("published_at"))).
		Limit(10).
		All(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, b := range books {
		fmt.Println(b.Title, b.Price)
	}
}

// First returns the first row, or liteorm.ErrNoRows when there is none.
func ExampleSelectBuilder_First() {
	ctx := context.Background()
	cheapest, err := query.Select[Book](db).
		OrderBy(query.Asc(query.Col[float64]("price"))).
		First(ctx)
	switch {
	case liteorm.IsNoRows(err):
		fmt.Println("no books")
	case err != nil:
		fmt.Println(err)
	default:
		fmt.Println(cheapest.Title)
	}
}

// A join's ON condition spans tables, so it is SQL. Of qualifies a column with
// its table; a column the model lacks, such as the joined table's name, is
// marked Unvalidated.
func ExampleSelectBuilder_InnerJoin() {
	ctx := context.Background()
	books, err := query.Select[Book](db).
		InnerJoin("authors", "authors.id = books.author_id").
		Filter(query.Col[string]("name").Of("authors").Unvalidated().Eq("Ursula K. Le Guin")).
		All(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(books), "books")
}

// WithCTE names a subquery; From reads from it.
func ExampleSelectBuilder_WithCTE() {
	ctx := context.Background()
	recent := query.Select[Book](db).
		Filter(query.Col[time.Time]("published_at").Ge(time.Now().AddDate(-1, 0, 0)))
	cheap, err := query.Select[Book](db).
		WithCTE("recent_books", recent).
		From("recent_books").
		Filter(query.Col[float64]("price").Lt(20)).
		All(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(cheap), "cheap recent books")
}

// A Repo writes and reads one model by its primary key. Insert reads the
// generated key back into the value.
func ExampleRepo() {
	ctx := context.Background()
	books := query.NewRepo[Book](db)

	b := Book{Title: "The Dispossessed", AuthorID: 1, Price: 18.5, PublishedAt: time.Now()}
	if err := books.Insert(ctx, &b); err != nil {
		fmt.Println(err)
		return
	}
	got, err := books.Get(ctx, b.ID)
	if err != nil {
		fmt.Println(err)
		return
	}
	got.Price = 16
	if err := books.Update(ctx, &got); err != nil {
		fmt.Println(err)
	}
}

// Upsert inserts a row or, when it conflicts on the given columns, updates the
// existing one.
func ExampleRepo_Upsert() {
	ctx := context.Background()
	a := Author{ID: 1, Name: "Ursula K. Le Guin"}
	err := query.NewRepo[Author](db).Upsert(ctx, &a, query.OnConflict("id").DoUpdate("name"))
	if err != nil {
		fmt.Println(err)
	}
}
