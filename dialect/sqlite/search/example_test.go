package search_test

import (
	"context"
	"fmt"
	"log"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// Recipe declares one full-text index over its title and body; AutoMigrate
// creates it and keeps it in sync with every write.
type Recipe struct {
	ID    int64
	Title string
	Body  string
}

func (Recipe) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title", "Body")}
}

// Declare a full-text index on a model, write rows through the orm, and run a
// ranked full-text query that returns the models.
func ExampleSearcher_FullText() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if err := orm.AutoMigrate[Recipe](ctx, db); err != nil {
		log.Fatal(err)
	}
	recipes := orm.NewRepo[Recipe](db)
	for _, r := range []Recipe{
		{Title: "Tomato soup", Body: "Simmer tomatoes with garlic, then blend."},
		{Title: "Garlic bread", Body: "Garlic butter, garlic salt and more garlic on a baguette."},
		{Title: "Pancakes", Body: "Flour, eggs and milk, cooked on a hot pan."},
	} {
		if err := recipes.Create(ctx, &r); err != nil {
			log.Fatal(err)
		}
	}

	hits, err := search.For[Recipe](db).FullText(ctx, search.Term("garlic"), 10)
	if err != nil {
		log.Fatal(err)
	}
	for _, h := range hits {
		fmt.Println(h.Model.Title)
	}
	// Output:
	// Garlic bread
	// Tomato soup
}
