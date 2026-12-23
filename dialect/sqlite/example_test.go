package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"log"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// Open an in-memory database, create a table for a model, write a row and
// read it back.
func ExampleOpen() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	type Note struct {
		ID   int64
		Body string
	}
	if err := orm.AutoMigrate[Note](ctx, db); err != nil {
		log.Fatal(err)
	}
	notes := orm.NewRepo[Note](db)
	n := Note{Body: "hello, sqlite"}
	if err := notes.Create(ctx, &n); err != nil {
		log.Fatal(err)
	}
	got, err := notes.Get(ctx, n.ID)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(got.ID, got.Body)
	// Output: 1 hello, sqlite
}

// The orm front-end: migrate a model, create rows, and read them back through
// a filtered, ordered repository.
func ExampleOpen_orm() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	type Book struct {
		ID    int64
		Title string
		Year  int
	}
	if err := orm.AutoMigrate[Book](ctx, db); err != nil {
		log.Fatal(err)
	}
	books := orm.NewRepo[Book](db)
	for _, b := range []Book{{Title: "Dune", Year: 1965}, {Title: "Neuromancer", Year: 1984}, {Title: "Hyperion", Year: 1989}} {
		if err := books.Create(ctx, &b); err != nil {
			log.Fatal(err)
		}
	}

	recent, err := books.Filter(query.Col[int]("year").Gt(1980)).OrderBy(query.Desc(query.Col[int]("year"))).Find(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, b := range recent {
		fmt.Println(b.Year, b.Title)
	}
	oldest, err := books.OrderBy(query.Asc(query.Col[int]("year"))).First(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("oldest:", oldest.Title)
	// Output:
	// 1989 Hyperion
	// 1984 Neuromancer
	// oldest: Dune
}

// The query front-end: insert and get through a typed repository, then select
// with a filter, an order and a limit.
func ExampleOpen_query() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	type Product struct {
		ID    int64
		Name  string
		Price float64
	}
	if err := orm.AutoMigrate[Product](ctx, db); err != nil {
		log.Fatal(err)
	}
	products := query.NewRepo[Product](db)
	for _, p := range []Product{{Name: "pen", Price: 2.5}, {Name: "notebook", Price: 6}, {Name: "lamp", Price: 30}, {Name: "eraser", Price: 1}} {
		if err := products.Insert(ctx, &p); err != nil {
			log.Fatal(err)
		}
	}
	lamp, err := products.Get(ctx, 3)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("get:", lamp.Name)

	price := query.Col[float64]("price")
	cheapest, err := query.Select[Product](db).
		Filter(price.Lt(10)).
		OrderBy(query.Asc(price)).
		Limit(2).
		All(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range cheapest {
		fmt.Println(p.Name, p.Price)
	}
	// Output:
	// get: lamp
	// eraser 1
	// pen 2.5
}

// liteorm.Transaction commits when its function returns nil and rolls back
// when it returns an error, so a transfer is applied whole or not at all.
func ExampleOpen_transaction() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	type Account struct {
		ID      int64
		Balance int
	}
	if err := orm.AutoMigrate[Account](ctx, db); err != nil {
		log.Fatal(err)
	}
	accounts := orm.NewRepo[Account](db)
	from, to := Account{Balance: 100}, Account{Balance: 0}
	_ = accounts.Create(ctx, &from)
	_ = accounts.Create(ctx, &to)

	transfer := func(amount int) error {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			repo := orm.NewRepo[Account](tx)
			a, err := repo.Get(ctx, from.ID)
			if err != nil {
				return err
			}
			b, err := repo.Get(ctx, to.ID)
			if err != nil {
				return err
			}
			a.Balance -= amount
			b.Balance += amount
			if err := repo.Update(ctx, &a); err != nil {
				return err
			}
			if err := repo.Update(ctx, &b); err != nil {
				return err
			}
			if a.Balance < 0 {
				return errors.New("insufficient funds")
			}
			return nil
		})
	}

	fmt.Println(transfer(60))
	fmt.Println(transfer(60))
	a, _ := accounts.Get(ctx, from.ID)
	b, _ := accounts.Get(ctx, to.ID)
	fmt.Println(a.Balance, b.Balance)
	// Output:
	// <nil>
	// insufficient funds
	// 40 60
}
