// Command backends runs one program unchanged on any LiteORM backend: it opens
// the database a flag names, then shows a field codec, an observer that counts
// statements, and liteorm.TransactionRetry around a read-modify-write that
// concurrent workers race on.
//
// Choose the backend with -backend and give its DSN with -dsn:
//
//	go run . -backend postgres -dsn 'postgres://user:pw@localhost:5432/app?sslmode=disable'
//	go run . -backend mysql -dsn 'user:pw@tcp(localhost:3306)/app?parseTime=true'
//	go run . -backend sqlserver -dsn 'sqlserver://user:pw@localhost:1433?database=app'
//
// With no flags it runs on a SQLite file in a temporary directory, removed on
// exit. On a server it works in a table named backends_items, which it creates
// if missing; it deletes the rows it wrote and leaves the empty table behind.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	liteorm "liteorm.org"
	"liteorm.org/codec"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// Item is the model every step works on. Tags is stored through the "csv"
// codec registered in init; Version guards the read-modify-write.
type Item struct {
	ID      int64
	Name    string
	Stock   int64
	Tags    []string `orm:"tags,codec:csv"`
	Version int64
}

func (Item) TableName() string { return "backends_items" }

// storedItem reads the same table without the codec, to show the stored form.
type storedItem struct {
	ID   int64
	Tags string
}

func (storedItem) TableName() string { return "backends_items" }

func init() {
	// A field codec turns a Go value into its column value and back; this one
	// stores a []string as comma-separated text.
	codec.Register("csv", codec.Func(
		func(v []string) (string, error) { return strings.Join(v, ","), nil },
		func(s string) ([]string, error) {
			if s == "" {
				return nil, nil
			}
			return strings.Split(s, ","), nil
		},
	))
}

// statementCounter is a liteorm.Observer that counts every statement the
// handle runs, by kind.
type statementCounter struct{ queries, execs atomic.Int64 }

func (c *statementCounter) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (c *statementCounter) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	switch ev.Op {
	case liteorm.OpQuery:
		c.queries.Add(1)
	case liteorm.OpExec:
		c.execs.Add(1)
	}
}

func main() {
	backend := flag.String("backend", "", "postgres, mysql or sqlserver; empty for a temporary SQLite file")
	dsn := flag.String("dsn", "", "the backend's DSN")
	flag.Parse()
	if err := run(*backend, *dsn); err != nil {
		log.Fatal(err)
	}
}

func run(backend, dsn string) error {
	ctx := context.Background()
	counter := &statementCounter{}
	db, cleanup, err := open(ctx, backend, dsn, liteorm.WithObserver(counter))
	if err != nil {
		return err
	}
	defer cleanup()
	fmt.Println("backend:", db.Dialect().Name())

	if err := orm.AutoMigrate[Item](ctx, db); err != nil {
		return err
	}
	items := orm.NewRepo[Item](db)

	// 1. The codec: the Go field is a []string, the column holds text.
	item := Item{Name: "widget", Tags: []string{"blue", "small"}}
	if err := items.Create(ctx, &item); err != nil {
		return err
	}
	defer func() { _ = items.Delete(ctx, &item) }()
	stored, err := query.Select[storedItem](db).Filter(query.Col[int64]("id").Eq(item.ID)).First(ctx)
	if err != nil {
		return err
	}
	back, err := items.Get(ctx, item.ID)
	if err != nil {
		return err
	}
	fmt.Printf("codec: stored %q, read back %q\n", stored.Tags, back.Tags)

	// 2. TransactionRetry around a read-modify-write. Each worker reads the
	// item, adds one to its stock and writes it back only if the version it
	// read is still current. A worker that loses the race returns
	// ErrSerialization, which TransactionRetry treats as retryable: it rolls
	// back and runs the whole function again on a fresh transaction.
	const workers, perWorker = 4, 5
	var attempts atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range perWorker {
				errs <- addStock(ctx, db, item.ID, &attempts)
			}
		})
	}
	go func() { wg.Wait(); close(errs) }()
	for err := range errs {
		if err != nil {
			return err
		}
	}
	final, err := items.Get(ctx, item.ID)
	if err != nil {
		return err
	}
	fmt.Printf("retry: stock %d after %d increments (%d retried after a conflict)\n",
		final.Stock, workers*perWorker, attempts.Load()-workers*perWorker)
	if final.Stock != workers*perWorker {
		return fmt.Errorf("lost an update: stock is %d, want %d", final.Stock, workers*perWorker)
	}

	// 3. The observer saw every statement above, retries included.
	fmt.Printf("observer: %d queries, %d execs\n", counter.queries.Load(), counter.execs.Load())
	return nil
}

// errStale reports that another transaction changed the row since it was read.
// It wraps liteorm.ErrSerialization so TransactionRetry retries it.
var errStale = fmt.Errorf("stale read-modify-write: %w", liteorm.ErrSerialization)

// addStock adds one to the item's stock in a transaction, retried on conflict.
func addStock(ctx context.Context, db *liteorm.DB, id int64, attempts *atomic.Int64) error {
	policy := liteorm.RetryPolicy{MaxAttempts: 50}
	return liteorm.TransactionRetry(ctx, db, policy, func(tx *liteorm.Tx) error {
		attempts.Add(1)
		it, err := query.Select[Item](tx).Filter(query.Col[int64]("id").Eq(id)).First(ctx)
		if err != nil {
			return err
		}
		n, err := query.Update[Item](tx).
			Set(query.Col[int64]("stock").To(it.Stock+1), query.Col[int64]("version").Inc(1)).
			Filter(query.Col[int64]("id").Eq(id), query.Col[int64]("version").Eq(it.Version)).
			Exec(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return errStale
		}
		return nil
	})
}

// open opens the backend, or a SQLite file in a temporary directory when
// backend is empty. cleanup closes the database and removes that directory.
func open(ctx context.Context, backend, dsn string, opts ...liteorm.Option) (*liteorm.DB, func(), error) {
	if backend != "" && dsn == "" {
		return nil, nil, errors.New("-backend needs a -dsn")
	}
	var db *liteorm.DB
	var err error
	switch backend {
	case "postgres":
		db, err = postgres.Open(ctx, dsn, opts...)
	case "mysql":
		db, err = mysql.Open(ctx, dsn, opts...)
	case "sqlserver":
		db, err = mssql.Open(ctx, dsn, opts...)
	case "":
		dir, derr := os.MkdirTemp("", "liteorm-backends-*")
		if derr != nil {
			return nil, nil, derr
		}
		db, err = sqlite.Open(ctx, filepath.Join(dir, "app.db"), opts...)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, nil, err
		}
		return db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }, nil
	default:
		return nil, nil, fmt.Errorf("unknown backend %q: want postgres, mysql or sqlserver", backend)
	}
	if err != nil {
		return nil, nil, err
	}
	return db, func() { _ = db.Close() }, nil
}
