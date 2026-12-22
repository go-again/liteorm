package orm_test

import (
	"context"
	"fmt"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// db is an open database. It comes from a backend's Open, such as
// sqlite.Open(ctx, "app.db") or postgres.Open(ctx, dsn).
var db *liteorm.DB

// Writer is a model. The first token of an orm tag is the column name (empty
// keeps the default); the options after it shape the column. An int64 ID is
// the auto-increment primary key by convention.
type Writer struct {
	ID        int64
	Email     string    `orm:"email,unique,notnull"`
	Name      string    `orm:",size:120"`
	CreatedAt time.Time `orm:"created_at,autocreatetime"`
	Essays    []Essay   // has-many: Essay.WriterID refers to Writer.ID
}

func (Writer) TableName() string { return "writers" }

// Essay belongs to a Writer through WriterID.
type Essay struct {
	ID       int64
	WriterID int64 `orm:"writer_id,index"`
	Title    string
	Words    int
}

func (Essay) TableName() string { return "essays" }

// AutoMigrate creates the table, its indexes and constraints, or adds what an
// existing table lacks; Create inserts a model and reads its key back.
func Example() {
	ctx := context.Background()
	if err := orm.AutoMigrateAll(ctx, db, []any{Writer{}, Essay{}}); err != nil {
		fmt.Println(err)
		return
	}
	writers := orm.NewRepo[Writer](db)
	w := Writer{Email: "ada@example.com", Name: "Ada"}
	if err := writers.Create(ctx, &w); err != nil {
		fmt.Println(err)
		return
	}
	first, err := writers.Filter(query.Col[string]("email").Eq("ada@example.com")).First(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(first.ID == w.ID, first.CreatedAt.IsZero())
}

// SchemaOf resolves a model's tags without a database: the table, its columns
// and their options.
func ExampleSchemaOf() {
	s, err := orm.SchemaOf[Writer]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(s.Table, s.PK.Column)
	for _, f := range s.Fields {
		fmt.Printf("%s unique=%v notnull=%v autocreate=%v\n", f.Column, f.Unique, f.NotNull, f.AutoCreate)
	}
	// Output:
	// writers id
	// id unique=false notnull=true autocreate=false
	// email unique=true notnull=true autocreate=false
	// name unique=false notnull=false autocreate=false
	// created_at unique=false notnull=false autocreate=true
}

// Load fills a relation of many models in one query, never one per model.
func ExampleLoad() {
	ctx := context.Background()
	writers, err := orm.NewRepo[Writer](db).Find(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := orm.Load[Writer, Essay](ctx, db, writers, "Essays"); err != nil {
		fmt.Println(err)
		return
	}
	for _, w := range writers {
		fmt.Println(w.Name, len(w.Essays))
	}
}

// Filter, OrderBy and Limit scope the reads of a Repo view; the Repo itself is
// unchanged.
func ExampleRepo_Filter() {
	ctx := context.Background()
	long, err := orm.NewRepo[Essay](db).
		Filter(query.Col[int]("words").Ge(5000)).
		OrderBy(query.Desc(query.Col[int]("words"))).
		Limit(10).
		Find(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(long), "long essays")
}

// Where adds an SQL fragment to the read scope, its values bound through ?
// markers.
func ExampleRepo_Where() {
	ctx := context.Background()
	n, err := orm.NewRepo[Essay](db).Where("words BETWEEN ? AND ?", 1000, 2000).Count(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(n, "essays of 1000 to 2000 words")
}
