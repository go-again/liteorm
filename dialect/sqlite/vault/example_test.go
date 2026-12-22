package vault_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"liteorm.org/dialect/sqlite/vault"
	"liteorm.org/orm"
)

// Open a live, compressed vault, use it through the orm like any database, and
// check that the file on disk is far smaller than the text stored in it.
func ExampleOpen() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "vault-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "notes.vault")

	db, err := vault.Open(ctx, path)
	if err != nil {
		log.Fatal(err)
	}
	type Note struct {
		ID   int64
		Body string
	}
	if err := orm.AutoMigrate[Note](ctx, db); err != nil {
		log.Fatal(err)
	}
	notes := orm.NewRepo[Note](db)
	body := strings.Repeat("compressible text ", 200)
	for range 100 {
		if err := notes.Create(ctx, &Note{Body: body}); err != nil {
			log.Fatal(err)
		}
	}
	n, err := notes.Count(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if err := db.Close(); err != nil {
		log.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("notes:", n)
	fmt.Println("plain SQLite file:", bytes.HasPrefix(raw, []byte("SQLite format 3")))
	fmt.Println("smaller than its text:", len(raw) < int(n)*len(body)/4)
	// Output:
	// notes: 100
	// plain SQLite file: false
	// smaller than its text: true
}
