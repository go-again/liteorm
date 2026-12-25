// Command withgorm shows a program that moves from GORM to LiteORM one package at a
// time. The orders package is still on GORM and the audit package is on LiteORM, and
// placing an order stores the rows of both in one transaction, which GORM begins.
//
// It runs on a SQLite file in a temporary directory, or on Postgres with
//
//	go run . -postgres 'postgres://user:pw@localhost:5432/app?sslmode=disable'
//
// where it works in the tables withgorm_orders and withgorm_audits, which it creates and
// drops again.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"gorm.io/gorm"
	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// Order is a model of the package on GORM.
type Order struct {
	ID     int64 `gorm:"primaryKey"`
	Item   string
	Status string
}

func (Order) TableName() string { return "withgorm_orders" }

// Audit is a model of the package on LiteORM.
type Audit struct {
	ID   int64
	Text string
}

func (Audit) TableName() string { return "withgorm_audits" }

var errSoldOut = errors.New("sold out")

// record is the package on LiteORM. It takes a database or a transaction, as it will when
// its callers have moved too.
func record(ctx context.Context, db liteorm.Transactor, text string) error {
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		return orm.NewRepo[Audit](tx).Create(ctx, &Audit{Text: text})
	})
}

// place is the package on GORM. It begins the transaction and GORM ends it.
func place(ctx context.Context, db *liteorm.DB, g *gorm.DB, item string, inStock bool) error {
	return g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		order := Order{Item: item, Status: "new"}
		if err := tx.Create(&order).Error; err != nil {
			return err
		}
		ltx, err := lite(db, tx)
		if err != nil {
			return err
		}
		if err := record(ctx, ltx, "ordered "+item); err != nil {
			return err
		}
		if !inStock {
			return errSoldOut // undoes the order and its audit
		}
		return tx.Model(&order).Update("status", "placed").Error
	})
}

func main() {
	dsn := flag.String("postgres", "", "the DSN of a Postgres database; empty for a temporary SQLite file")
	flag.Parse()
	if err := run(context.Background(), *dsn); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dsn string) (err error) {
	db, closeDB, err := open(ctx, dsn)
	if err != nil {
		return err
	}
	defer closeDB()
	g, err := openGORM(db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, g.Migrator().DropTable(&Order{}, "withgorm_audits")) }()
	if err := g.AutoMigrate(&Order{}); err != nil {
		return err
	}
	if err := orm.AutoMigrate[Audit](ctx, db); err != nil {
		return err
	}

	if err := place(ctx, db, g, "lamp", true); err != nil {
		return err
	}
	if err := place(ctx, db, g, "chair", false); !errors.Is(err, errSoldOut) {
		return fmt.Errorf("want %w, got %w", errSoldOut, err)
	}

	var orders []Order
	if err := g.Find(&orders).Error; err != nil {
		return err
	}
	audits, err := orm.NewRepo[Audit](db).Find(ctx)
	if err != nil {
		return err
	}
	fmt.Println("orders, read with GORM:")
	for _, o := range orders {
		fmt.Printf("  %s, %s\n", o.Item, o.Status)
	}
	fmt.Println("audits, read with LiteORM:")
	for _, a := range audits {
		fmt.Printf("  %s\n", a.Text)
	}
	return nil
}

func open(ctx context.Context, dsn string) (*liteorm.DB, func(), error) {
	if dsn != "" {
		db, err := postgres.Open(ctx, dsn)
		return db, func() { _ = db.Close() }, err
	}
	dir, err := os.MkdirTemp("", "liteorm-withgorm-*")
	if err != nil {
		return nil, nil, err
	}
	db, err := sqlite.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	return db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }, nil
}
