package migrate_test

import (
	"context"
	"fmt"
	"testing/fstest"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
)

// db is an open database. It comes from a backend's Open, such as
// sqlite.Open(ctx, "app.db") or postgres.Open(ctx, dsn).
var db *liteorm.DB

// Load reads a directory of migrations, here an in-memory one; an embed.FS
// works the same way. It reads golang-migrate pairs, goose-annotated files and
// plain numbered files, and sorts them by version.
func ExampleLoad() {
	fsys := fstest.MapFS{
		"001_users.up.sql":   {Data: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);")},
		"001_users.down.sql": {Data: []byte("DROP TABLE users;")},
		"002_email.sql": {Data: []byte(`-- +goose Up
ALTER TABLE users ADD COLUMN email TEXT;
-- +goose Down
ALTER TABLE users DROP COLUMN email;
`)},
		"003_seed.sql": {Data: []byte("INSERT INTO users (id, name) VALUES (1, 'admin');")},
	}
	migs, err := migrate.Load(fsys)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, m := range migs {
		fmt.Printf("%d %s reversible=%v\n", m.Version, m.Name, m.Down != "")
	}
	// Output:
	// 1 users reversible=true
	// 2 email reversible=true
	// 3 seed reversible=false
}

// A Migrator applies the pending migrations in order, each in its own
// transaction, and records the applied versions in the database.
func ExampleMigrator() {
	ctx := context.Background()
	migs, err := migrate.Load(fstest.MapFS{
		"001_users.up.sql":   {Data: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);")},
		"001_users.down.sql": {Data: []byte("DROP TABLE users;")},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	m := migrate.New(db)
	applied, err := m.Up(ctx, migs)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("applied", applied)

	// Rollback undoes the most recent applied migration.
	undone, err := m.Rollback(ctx, migs)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("rolled back", undone)
}

// A GoMigrator runs migrations written as Go functions, each once, whatever place in the
// list it was added at. This one takes over the history that gormigrate kept.
func ExampleGoMigrator() {
	ctx := context.Background()
	migs := []migrate.GoMigration{
		{Name: "202601021504", Up: func(ctx context.Context, db liteorm.Transactor) error {
			_, err := db.ExecContext(ctx, "UPDATE users SET name = TRIM(name)")
			return err
		}},
		{Name: "202602031200", NoTx: true, Up: func(ctx context.Context, db liteorm.Transactor) error {
			_, err := db.ExecContext(ctx, "CREATE INDEX CONCURRENTLY idx_users_name ON users (name)")
			return err
		}},
	}
	m := migrate.NewGoMigrator(db, migrate.WithHistoryTable("migrations", "id"))
	ran, err := m.Up(ctx, migs)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("ran", ran)
}
