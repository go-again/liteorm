package conformance_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// seedOldItems creates ad_old_items with two rows through db (and nothing else).
func seedOldItems(t *testing.T, db *liteorm.DB) {
	t.Helper()
	ctx := context.Background()
	dropTables(t, db, "ad_notes", "ad_items", "ad_old_items")
	t.Cleanup(func() { dropTables(t, db, "ad_notes", "ad_items", "ad_old_items") })
	if err := orm.AutoMigrate[adItemV1](ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if err := orm.NewRepo[adItemV1](db).Create(ctx, &adItemV1{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
}

// openDeferred opens the SQLite file at path with the deferred transaction lock,
// so a transaction holds no lock until its first statement. The adoption tests
// use it for the adopting handle to race a concurrent write into the window
// between BEGIN and the adoption's own lock statement, which the default
// BEGIN IMMEDIATE closes.
func openDeferred(t *testing.T, path string, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	db, err := sqlite.OpenConfig(t.Context(), gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas(), TxLock: "deferred"}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// openPair opens two handles on one SQLite file: other plays a concurrent
// process; the observer hooks run on the returned db only, which takes no lock
// at BEGIN (see openDeferred).
func openPair(t *testing.T, hooks ...liteorm.Observer) (db, other *liteorm.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pair.db")
	other, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	return openDeferred(t, path, liteorm.WithObserver(hooks...)), other
}

// TestAdoptReplansUnderLock: the plan sees the previous table with rows and the
// current one empty; then, just before the adoption takes its lock, another
// process writes a row into the current table. The adoption must read the state
// again under its lock and refuse to merge, instead of acting on its first plan
// and dropping the table that now holds a row.
func TestAdoptReplansUnderLock(t *testing.T) {
	ctx := context.Background()
	var other *liteorm.DB
	raced := false
	db, other := openPair(t, statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
		if !raced && ev.Op == liteorm.OpExec { // the transaction's first statement: the lock
			raced = true
			if err := orm.NewRepo[adItem](other).Create(ctx, &adItem{Name: "written meanwhile"}); err != nil {
				t.Errorf("other process write: %v", err)
			}
		}
		return ctx
	}))
	seedOldItems(t, other)
	if err := orm.AutoMigrate[adItem](ctx, other); err != nil { // an earlier run left it empty
		t.Fatal(err)
	}

	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if !raced {
		t.Fatal("the adoption ran no statement to race with")
	}
	if err == nil || !strings.Contains(err.Error(), "both tables have rows") {
		t.Fatalf("err = %v, want the refusal to merge two tables with rows (the lock must be taken before the state is read)", err)
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": true})
	if countRows(t, db, "ad_items") != 1 || countRows(t, db, "ad_old_items") != 2 {
		t.Fatal("a refused adoption changed the tables' rows")
	}
}

// TestAdoptSQLiteLockTouchesNoTable: on SQLite the adoption's write lock must not
// be a statement on the previous table, which would run that table's delete
// triggers and foreign key checks. Schemas those reject get past the lock: a
// REFERENCES to a column that isn't unique adopts, and a trigger left pointing at
// a dropped table adopts or fails at the rename with the rename's own error,
// depending on the SQLite version.
func TestAdoptSQLiteLockTouchesNoTable(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ name, ddl string }{
		{"ReferenceToNonUniqueColumn", "CREATE TABLE ad_notes (id INTEGER PRIMARY KEY, item_name TEXT REFERENCES ad_old_items(name))"},
		{"DanglingTrigger", "CREATE TRIGGER ad_old_items_ad AFTER DELETE ON ad_old_items BEGIN DELETE FROM ad_old_items_fts WHERE rowid = old.id; END"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, _ := openPair(t)
			seedOldItems(t, db)
			if _, err := db.Exec(ctx, c.ddl); err != nil {
				t.Fatal(err)
			}
			err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
			if err != nil {
				// Acceptable only as the rename's own error, rolled back.
				if !strings.HasPrefix(err.Error(), `orm: adopt previous tables: rename "ad_old_items" to "ad_items": `) || strings.Contains(err.Error(), "lock") {
					t.Fatalf("err = %v, want the adoption to succeed or the rename to report its own error", err)
				}
				assertTables(t, db, map[string]bool{"ad_old_items": true, "ad_items": false})
				return
			}
			assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
			if n := countRows(t, db, "ad_items"); n != 2 {
				t.Fatalf("ad_items = %d rows, want 2", n)
			}
		})
	}
}

// TestSQLiteLockDatabaseSQLBlocksWriters: the SQLite lock statement, run first in
// a transaction, holds the database write lock until commit.
func TestSQLiteLockDatabaseSQLBlocksWriters(t *testing.T) {
	ctx := context.Background()
	db, other := openPair(t)
	seedOldItems(t, db)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, db.Dialect().(dialect.DatabaseLocker).LockDatabaseSQL()); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- orm.NewRepo[adItemV1](other).Create(ctx, &adItemV1{Name: "c"}) }()
	select {
	case err := <-wrote:
		t.Fatalf("a writer got through while the lock was held (err = %v)", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil {
		t.Fatalf("writer after commit: %v", err)
	}
}

// --- table-lock bookkeeping, exercised on SQLite ---------------------------

// sqliteForwarder is SQLite's dialect with the capabilities auto-migrate uses
// re-exposed, minus any lock: tests embed it to swap the locking model.
type sqliteForwarder struct{ dialect.Dialect }

func (d sqliteForwarder) SchemaRules() dialect.SchemaRules {
	return d.Dialect.(dialect.SchemaRuler).SchemaRules()
}
func (d sqliteForwarder) TablesQuery() string { return d.Dialect.(dialect.TableLister).TablesQuery() }
func (d sqliteForwarder) ColumnsQuery(t string) string {
	return d.Dialect.(dialect.Introspector).ColumnsQuery(t)
}
func (d sqliteForwarder) ColumnsFullQuery(t string) string {
	return d.Dialect.(dialect.ColumnIntrospector).ColumnsFullQuery(t)
}
func (d sqliteForwarder) IndexesQuery(t string) string {
	return d.Dialect.(dialect.IndexIntrospector).IndexesQuery(t)
}
func (d sqliteForwarder) ForeignKeysQuery() string {
	return d.Dialect.(dialect.ForeignKeyIntrospector).ForeignKeysQuery()
}
func (d sqliteForwarder) RenameTableSQL(from, to string) string {
	return d.Dialect.(dialect.TableRenamer).RenameTableSQL(from, to)
}

// tableLockingSQLite locks table by table, as Postgres and SQL Server do.
type tableLockingSQLite struct{ sqliteForwarder }

// LockTableSQL accepts only LockBlockAll, the mode adoption must ask for; any
// other renders a statement that fails, failing the adoption.
func (d tableLockingSQLite) LockTableSQL(t string, mode dialect.LockMode) string {
	if mode != dialect.LockBlockAll {
		return "SELECT adoption_must_lock_block_all"
	}
	return "DELETE FROM " + string(d.QuoteIdent(nil, t)) + " WHERE 0"
}

// openTableLocking opens db on other's file with table locks and records every
// statement it runs; hook, when set, runs before each one, then any extra
// observers. db takes no lock at BEGIN (see openDeferred).
func openTableLocking(t *testing.T, hook func(ev *liteorm.QueryEvent), extra ...liteorm.Observer) (db, other *liteorm.DB, stmts *[]string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tablelock.db")
	other, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	base := openDeferred(t, path)
	stmts = new([]string)
	db = liteorm.New(base.Querier(), tableLockingSQLite{sqliteForwarder{base.Dialect()}}, liteorm.WithObserver(statementHook(
		func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
			*stmts = append(*stmts, ev.SQL)
			if hook != nil {
				hook(ev)
			}
			return ctx
		})), liteorm.WithObserver(extra...))
	return db, other, stmts
}

// firstLock reports whether ev is the first table lock of an attempt (the
// statement before it was not a lock), which runs before this handle holds any.
func firstLock(stmts *[]string, ev *liteorm.QueryEvent) bool {
	isLock := func(q string) bool { return strings.HasPrefix(q, "DELETE FROM ") && strings.HasSuffix(q, " WHERE 0") }
	n := len(*stmts)
	return isLock(ev.SQL) && (n < 2 || !isLock((*stmts)[n-2]))
}

// TestAdoptLocksTablesTheReplanAdds: the plan finds no current table, so only the
// previous one is locked; meanwhile another process creates the current table,
// empty. The plan under the lock now has to drop it, so that table must be
// locked before it is dropped: the attempt is rolled back and retried.
func TestAdoptLocksTablesTheReplanAdds(t *testing.T) {
	ctx := context.Background()
	var other *liteorm.DB
	var stmts *[]string
	created := false
	db, other, stmts := openTableLocking(t, func(ev *liteorm.QueryEvent) {
		if !created && firstLock(stmts, ev) {
			created = true
			if err := orm.AutoMigrate[adItem](ctx, other); err != nil {
				t.Errorf("other process: %v", err)
			}
		}
	})
	seedOldItems(t, other)

	if err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items")); err != nil {
		t.Fatal(err)
	}
	lock := slices.Index(*stmts, `DELETE FROM "ad_items" WHERE 0`)
	drop := slices.Index(*stmts, `DROP TABLE "ad_items"`)
	if drop < 0 || lock < 0 || lock > drop {
		t.Fatalf("ad_items must be locked before it is dropped; statements:\n%s", strings.Join(*stmts, "\n"))
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false})
	if n := countRows(t, db, "ad_items"); n != 2 {
		t.Fatalf("ad_items = %d rows, want 2", n)
	}
}

// TestAdoptGivesUpWhenTablesKeepChanging: another process creates or drops the
// current table before every attempt takes its first lock, so no plan survives
// its lock. The adoption retries a bounded number of times, then reports it,
// having changed nothing.
func TestAdoptGivesUpWhenTablesKeepChanging(t *testing.T) {
	ctx := context.Background()
	var other *liteorm.DB
	var stmts *[]string
	toggles := 0
	db, other, stmts := openTableLocking(t, func(ev *liteorm.QueryEvent) {
		if !firstLock(stmts, ev) {
			return
		}
		toggles++
		var err error
		if toggles%2 == 1 {
			err = orm.AutoMigrate[adItem](ctx, other)
		} else {
			_, err = other.Exec(ctx, `DROP TABLE "ad_items"`)
		}
		if err != nil {
			t.Errorf("other process: %v", err)
		}
	})
	seedOldItems(t, other)

	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if !errors.Is(err, orm.ErrAdoptionContended) || !strings.HasPrefix(err.Error(), "orm: adopt previous tables: ") || !strings.Contains(err.Error(), "3 attempts") {
		t.Fatalf("err = %v, want ErrAdoptionContended after a bounded retry that gives up", err)
	}
	if toggles != 3 {
		t.Fatalf("attempts = %d, want 3", toggles)
	}
	if countRows(t, db, "ad_old_items") != 2 {
		t.Fatal("the previous table lost rows")
	}
}

// TestAdoptLockFailureLeadsTheError: the attempts run out with a lock that failed
// on a table the adoption still needs (here a canceled statement; in production a
// lock timeout or a deadlock). The error reports that failure, not tables that
// kept changing.
func TestAdoptLockFailureLeadsTheError(t *testing.T) {
	ctx := context.Background()
	var other *liteorm.DB
	var stmts *[]string
	attempts, failLock := 0, false
	db, other, stmts := openTableLocking(t, func(ev *liteorm.QueryEvent) {
		if !firstLock(stmts, ev) {
			return
		}
		attempts++
		var err error
		switch attempts {
		case 1: // the current table appears after the plan
			err = orm.AutoMigrate[adItem](ctx, other)
		case 2: // and vanishes again
			_, err = other.Exec(ctx, `DROP TABLE "ad_items"`)
		case 3: // then the last attempt's lock on the previous table fails
			failLock = true
		}
		if err != nil {
			t.Errorf("other process: %v", err)
		}
	}, statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
		if failLock {
			failLock = false
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			return cctx
		}
		return ctx
	}))
	seedOldItems(t, other)

	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if err == nil || !strings.HasPrefix(err.Error(), `orm: adopt previous tables: lock "ad_old_items": `) || errors.Is(err, orm.ErrAdoptionContended) {
		t.Fatalf("err = %v, want the failed lock on ad_old_items to lead", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if countRows(t, db, "ad_old_items") != 2 {
		t.Fatal("the previous table lost rows")
	}
}

// otherSchemaSQLite lists ad_old_items among the connection's tables but not among
// those of its default schema, as SQL Server does for a table in a schema other
// than the login's default one.
type otherSchemaSQLite struct{ sqliteForwarder }

func (otherSchemaSQLite) SchemaTablesQuery() string {
	return "SELECT name FROM sqlite_schema WHERE type = 'table' AND name <> 'ad_old_items' ORDER BY name"
}

// TestAdoptChecksDefaultSchemaOnly: where the dialect lists the default schema's
// tables separately, adoption decides existence from that list alone, while the
// general table listing stays complete.
func TestAdoptChecksDefaultSchemaOnly(t *testing.T) {
	ctx := context.Background()
	base, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "schema.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })
	db := liteorm.New(base.Querier(), otherSchemaSQLite{sqliteForwarder{base.Dialect()}})
	seedOldItems(t, db)

	if err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items")); err != nil {
		t.Fatal(err)
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": true})
	if countRows(t, db, "ad_items") != 0 || countRows(t, db, "ad_old_items") != 2 {
		t.Fatal("a table outside the default schema was adopted")
	}
}

// --- an empty current table referenced from outside the adoption ------------

// adoptReferencedCurrentScenario: the empty current table is referenced by a
// foreign key from a table the adoption doesn't drop. SQLite drops it anyway (the
// reference then points at the adopted table); the other dialects refuse the
// DROP, and the error names the referencing table, with nothing changed.
func adoptReferencedCurrentScenario(t *testing.T, id conformance.BackendID, db *liteorm.DB) {
	ctx := context.Background()
	seedOldItems(t, db)
	if err := orm.AutoMigrate[adItem](ctx, db); err != nil {
		t.Fatal(err)
	}
	q := db.Dialect().QuoteIdent
	if _, err := db.Exec(ctx, "CREATE TABLE "+string(q(nil, "ad_notes"))+" (id INTEGER PRIMARY KEY, item_id BIGINT, FOREIGN KEY (item_id) REFERENCES "+string(q(nil, "ad_items"))+" (id))"); err != nil {
		t.Fatal(err)
	}
	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if id == conformance.BackendSQLite {
		if err != nil {
			t.Fatal(err)
		}
		assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": false, "ad_notes": true})
		return
	}
	if err == nil || !strings.Contains(err.Error(), "ad_notes") {
		t.Fatalf("err = %v, want the DROP's failure naming the referencing table", err)
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": true, "ad_notes": true})
	if countRows(t, db, "ad_old_items") != 2 {
		t.Fatal("the previous table lost rows")
	}
}

func TestAdoptReferencedCurrentSQLite(t *testing.T) {
	db, _ := openPair(t)
	adoptReferencedCurrentScenario(t, conformance.BackendSQLite, db)
}

func TestAdoptReferencedCurrentPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres adoption scenario")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptReferencedCurrentScenario(t, conformance.BackendPostgres, db)
}

func TestAdoptReferencedCurrentMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL adoption scenario")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptReferencedCurrentScenario(t, conformance.BackendMySQL, db)
}

func TestAdoptReferencedCurrentMariaDB(t *testing.T) {
	adoptReferencedCurrentScenario(t, conformance.BackendMariaDB, openMariaDB(t))
}

func TestAdoptReferencedCurrentMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the MSSQL adoption scenario")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	adoptReferencedCurrentScenario(t, conformance.BackendMSSQL, db)
}

// TestAdoptDropErrorNamesReferencingTables fails the DROP of an empty current
// table that a table outside the adoption references (SQLite itself would let the
// DROP through) and checks the error says which foreign keys stand in the way.
func TestAdoptDropErrorNamesReferencingTables(t *testing.T) {
	ctx := context.Background()
	failDrop := false
	db, _ := openPair(t, statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
		if failDrop && ev.SQL == `DROP TABLE "ad_items"` {
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			return cctx
		}
		return ctx
	}))
	seedOldItems(t, db)
	if err := orm.AutoMigrate[adItem](ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `CREATE TABLE ad_notes (id INTEGER PRIMARY KEY, item_id INTEGER REFERENCES ad_items(id))`); err != nil {
		t.Fatal(err)
	}
	failDrop = true
	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if err == nil || !strings.HasPrefix(err.Error(), `orm: adopt previous tables: drop empty "ad_items": `) || !strings.Contains(err.Error(), "foreign keys in ad_notes") {
		t.Fatalf("err = %v, want the failed drop naming ad_notes", err)
	}
	assertTables(t, db, map[string]bool{"ad_items": true, "ad_old_items": true})
}

// TestAdoptRenameErrorNamesTheStep: a rename that fails while applying the
// adoption is reported as an apply-time failure naming both tables, and the
// transaction leaves the previous table in place.
func TestAdoptRenameErrorNamesTheStep(t *testing.T) {
	ctx := context.Background()
	db, _ := openPair(t, statementHook(func(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
		if strings.HasPrefix(ev.SQL, "ALTER TABLE") && strings.Contains(ev.SQL, "RENAME") {
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			return cctx
		}
		return ctx
	}))
	seedOldItems(t, db)
	err := orm.AutoMigrate[adItem](ctx, db, orm.WithPreviousTableNames("ad_old_items"))
	if err == nil || !strings.HasPrefix(err.Error(), `orm: adopt previous tables: rename "ad_old_items" to "ad_items": `) {
		t.Fatalf("err = %v, want the failed rename naming both tables", err)
	}
	assertTables(t, db, map[string]bool{"ad_items": false, "ad_old_items": true})
}
