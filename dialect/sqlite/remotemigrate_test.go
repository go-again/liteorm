package sqlite_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// TestRemote_MigrationRefusedBeforeItBegins: a step outside a transaction with a statement
// that a remote session refuses is an error before any step runs, so the ledger isn't dirty
// and nothing is changed. The same rebuild in one block works, up and down.
func TestRemote_MigrationRefusedBeforeItBegins(t *testing.T) {
	const (
		rebuild = `PRAGMA foreign_keys=OFF;
CREATE TABLE parent_new (id INTEGER PRIMARY KEY, note TEXT);
INSERT INTO parent_new (id) SELECT id FROM parent;
DROP TABLE parent;
ALTER TABLE parent_new RENAME TO parent;
PRAGMA foreign_keys=ON;`
		block = "-- +goose StatementBegin\n" + rebuild + "\n-- +goose StatementEnd\n"
		first = "CREATE TABLE parent (id INTEGER PRIMARY KEY); CREATE TABLE child (p INTEGER REFERENCES parent (id) ON DELETE CASCADE); INSERT INTO parent VALUES (1); INSERT INTO child VALUES (1)"
	)
	ctx := context.Background()
	ledger := func(t *testing.T, m *migrate.Migrator, want uint64) {
		t.Helper()
		if v, dirty, err := m.Version(ctx); err != nil || v != want || dirty {
			t.Errorf("the ledger is at %d, dirty %v, %v; want %d and clean", v, dirty, err, want)
		}
	}
	children := func(t *testing.T, db *liteorm.DB) {
		t.Helper()
		if n, err := query.Raw[int64](ctx, db, "SELECT count(*) FROM child"); err != nil || n[0] != 1 {
			t.Errorf("%v rows in child, %v; want 1", n, err)
		}
	}
	for name, body := range map[string]string{
		"foreign keys":            rebuild,
		"foreign keys, not first": "CREATE TABLE before_it (id INTEGER); " + rebuild,
		"begin":                   "CREATE TABLE before_it (id INTEGER); BEGIN IMMEDIATE; DROP TABLE child; COMMIT",
	} {
		t.Run(name, func(t *testing.T) {
			db := openRemoteFake(t)
			migs := []migrate.Migration{{Version: 1, Name: "first", Up: first, Down: "DROP TABLE child"}, {Version: 2, Name: "rebuild", Up: body, UpNoTx: true}}
			refused := func(what string, n int, err error) {
				t.Helper()
				if n != 0 || !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), `"rebuild"`) {
					t.Errorf("%s = %d, %v; want ErrUnsupported naming the step", what, n, err)
				}
			}
			m := migrate.New(db)
			n, err := m.Up(ctx, migs)
			refused("Up", n, err)
			ledger(t, m, 0)
			if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
				n, err := migrate.New(p).Up(ctx, migs)
				refused("Up on a pinned connection", n, err)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ledger(t, m, 0)
			if n, err := m.UpTo(ctx, migs, 1); n != 1 || err != nil {
				t.Fatalf("UpTo(1) = %d, %v", n, err)
			}

			down := []migrate.Migration{migs[0]}
			down[0].Down, down[0].DownNoTx = body, true
			down[0].Name = "rebuild"
			n, err = m.Rollback(ctx, down)
			refused("Rollback", n, err)
			ledger(t, m, 1)
			children(t, db)
			if left, err := query.Raw[int64](ctx, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'before_it'"); err != nil || left[0] != 0 {
				t.Errorf("a statement of the refused step ran: %v, %v", left, err)
			}
		})
	}
	t.Run("block", func(t *testing.T) {
		db := openRemoteFake(t)
		m := migrate.New(db)
		migs := []migrate.Migration{{Version: 1, Name: "first", Up: first}, {Version: 2, Name: "rebuild", Up: block, UpNoTx: true, Down: block, DownNoTx: true}}
		if n, err := m.Up(ctx, migs); n != 2 || err != nil {
			t.Fatalf("Up = %d, %v", n, err)
		}
		ledger(t, m, 2)
		children(t, db)
		if n, err := m.Rollback(ctx, migs); n != 1 || err != nil {
			t.Fatalf("Rollback = %d, %v", n, err)
		}
		ledger(t, m, 1)
		children(t, db)
	})
}

// TestRemote_GoMigrationSetsForeignKeys: what a Go migration does isn't known before it runs,
// so on a remote session one that turns foreign keys off with a statement of its own is
// unfinished afterwards. One that sends the rebuild as one text works.
func TestRemote_GoMigrationSetsForeignKeys(t *testing.T) {
	ctx := context.Background()
	db := openRemoteFake(t)
	m := migrate.NewGoMigrator(db)
	step := func(text string) []migrate.GoMigration {
		return []migrate.GoMigration{{Name: "one", NoTx: true, Up: func(ctx context.Context, db liteorm.Transactor) error {
			_, err := db.ExecContext(ctx, text)
			return err
		}}}
	}
	if _, err := m.Up(ctx, step("PRAGMA foreign_keys=OFF")); !errors.Is(err, liteorm.ErrUnsupported) {
		t.Errorf("Up = %v, want ErrUnsupported", err)
	}
	if st, err := m.Status(ctx, step("")); err != nil || len(st) != 1 || st[0].State != migrate.StateUnfinished {
		t.Errorf("Status = %v, %v; want the migration unfinished", st, err)
	}
	if err := m.Forget(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if ran, err := m.Up(ctx, step("PRAGMA foreign_keys=OFF; CREATE TABLE rebuilt (id INTEGER); PRAGMA foreign_keys=ON")); len(ran) != 1 || err != nil {
		t.Errorf("Up = %v, %v", ran, err)
	}
}
