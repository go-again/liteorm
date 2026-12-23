// Package conformance is liteorm's cross-dialect conformance suite: one set of
// behavior-level scenarios run against every backend, so adding a backend is
// "implement the contracts and go green". The same scenarios run live on SQLite
// always, and on Postgres, MySQL, MariaDB and SQL Server when LITEORM_PG_DSN,
// LITEORM_MYSQL_DSN, LITEORM_MARIADB_DSN and LITEORM_MSSQL_DSN point at a
// database.
package conformance

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/gen"
	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// User is the shared model exercised by every scenario.
type User struct {
	ID        int64
	Name      string
	Email     string
	CreatedAt time.Time
}

func (User) TableName() string { return "users" }

// Backend describes a database under test: how to open a fresh handle, the
// dialect-specific CREATE TABLE, and an optional reset run before it.
type Backend struct {
	Name   string
	Open   func() (*liteorm.DB, error)
	Schema string
	Reset  string // e.g. "DROP TABLE IF EXISTS users" for a persistent server
	// PoolBulkInserter requires the opened pool to implement
	// liteorm.BulkInserter (Postgres, through COPY).
	PoolBulkInserter bool
}

func (b Backend) setup(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if b.Reset != "" {
		if _, err := db.ExecContext(ctx, b.Reset); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx, b.Schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return db
}

// Run executes every scenario against b.
func Run(t *testing.T, b Backend) {
	t.Run("CRUDAndReturning", func(t *testing.T) { crudAndReturning(t, b) })
	t.Run("QueryAllAndIter", func(t *testing.T) { queryAllAndIter(t, b) })
	t.Run("UpsertAndUniqueViolation", func(t *testing.T) { upsertAndUniqueViolation(t, b) })
	t.Run("NestedTxSavepointRollback", func(t *testing.T) { nestedTxSavepointRollback(t, b) })
	t.Run("RawEscapeHatch", func(t *testing.T) { rawEscapeHatch(t, b) })
	t.Run("QueryFinishersAndBulk", func(t *testing.T) { queryFinishersAndBulk(t, b) })
	t.Run("MigrateRunner", func(t *testing.T) { migrateRunner(t, b) })
	t.Run("MigrateStepRollback", func(t *testing.T) { migrateStepRollback(t, b) })
	t.Run("MigrateIrreversibleDown", func(t *testing.T) { migrateIrreversibleDown(t, b) })
	t.Run("CodegenFromDB", func(t *testing.T) { codegenFromDB(t, b) })
	t.Run("FieldCodecRoundTrip", func(t *testing.T) { codecRoundTrip(t, b) })
	t.Run("GormNamesAndCollision", func(t *testing.T) { gormNamesAndCollision(t, b) })
}

// cfDoc exercises field codecs across dialects: a JSON (TEXT) column and a gob
// (BLOB) column, both round-tripped through AutoMigrate and the repository.
type cfDoc struct {
	ID   int64          `orm:"id,pk"`
	Meta map[string]any `orm:"meta,codec:json"`
	Tags []string       `orm:"tags,codec:gob"`
}

func (cfDoc) TableName() string { return "cf_docs" }

func codecRoundTrip(t *testing.T, b Backend) {
	ctx := context.Background()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS cf_docs"); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[cfDoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[cfDoc](db)
	d := &cfDoc{Meta: map[string]any{"k": "v"}, Tags: []string{"a", "b"}}
	if err := repo.Create(ctx, d); err != nil {
		t.Fatalf("create: %v", err)
	}
	// orm read decodes both codecs.
	got, err := repo.Get(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta["k"] != "v" || len(got.Tags) != 2 || got.Tags[0] != "a" {
		t.Fatalf("orm codec round-trip on %s = %+v", b.Name, got)
	}
	// query front-end read decodes them the same way (uniform across front-ends).
	q, err := query.Select[cfDoc](db).Where("id = ?", d.ID).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if q.Meta["k"] != "v" || len(q.Tags) != 2 {
		t.Fatalf("query codec round-trip on %s = %+v", b.Name, q)
	}
}

func codegenFromDB(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t) // creates the users table

	models, err := gen.FromDB(ctx, db, "users")
	if err != nil {
		t.Fatalf("FromDB: %v", err)
	}
	if len(models) != 1 || models[0].Table != "users" {
		t.Fatalf("models = %+v", models)
	}
	cols := map[string]bool{}
	for _, f := range models[0].Fields {
		cols[f.Column] = true
	}
	for _, want := range []string{"id", "name", "email", "created_at"} {
		if !cols[want] {
			t.Errorf("introspected columns missing %q (have %+v)", want, models[0].Fields)
		}
	}

	var buf bytes.Buffer
	if err := gen.WriteModels(&buf, "models", models...); err != nil { // also validates valid Go
		t.Fatalf("WriteModels: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "func (Users) TableName()") || !strings.Contains(out, "UsersColumns") {
		t.Errorf("generated code unexpected:\n%s", out)
	}
}

func migrateRunner(t *testing.T, b Backend) {
	ctx := context.Background()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, tbl := range []string{"migdemo", "schema_migrations"} {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}

	migs := []migrate.Migration{
		{Version: 1, Name: "create", Up: "CREATE TABLE migdemo (id BIGINT NOT NULL)", Down: "DROP TABLE migdemo"},
		{Version: 2, Name: "seed", Up: "INSERT INTO migdemo (id) VALUES (1)", Down: "DELETE FROM migdemo"},
	}
	m := migrate.New(db)

	if n, err := m.Up(ctx, migs); err != nil || n != 2 {
		t.Fatalf("Up = %d, %v; want 2", n, err)
	}
	if v, dirty, _ := m.Version(ctx); v != 2 || dirty {
		t.Errorf("Version = %d dirty=%v; want 2,false", v, dirty)
	}
	if n, err := m.Up(ctx, migs); err != nil || n != 0 { // idempotent
		t.Errorf("re-Up = %d, %v; want 0", n, err)
	}
	if c := migCount(t, db); c != 1 {
		t.Errorf("after Up, migdemo rows = %d; want 1", c)
	}

	if n, err := m.Rollback(ctx, migs); err != nil || n != 1 { // rolls back the seed
		t.Fatalf("Rollback = %d, %v; want 1", n, err)
	}
	if v, _, _ := m.Version(ctx); v != 1 {
		t.Errorf("after Rollback, Version = %d; want 1", v)
	}
	if st, err := m.Status(ctx, migs); err != nil || !st[0].Applied || st[1].Applied {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if c := migCount(t, db); c != 0 {
		t.Errorf("after Rollback, migdemo rows = %d; want 0", c)
	}

	if n, err := m.DownTo(ctx, migs, 0); err != nil || n != 1 {
		t.Fatalf("DownTo(0) = %d, %v; want 1", n, err)
	}
	if v, _, _ := m.Version(ctx); v != 0 {
		t.Errorf("after DownTo(0), Version = %d; want 0", v)
	}
	if cols, _ := orm.IntrospectColumns(ctx, db, "migdemo"); len(cols) != 0 {
		t.Errorf("migdemo should be dropped, has %d columns", len(cols))
	}
}

// migrateStepRollback checks what a failing step leaves behind. On a dialect
// with transactional DDL the step rolls back whole — up or down — and the ledger
// stays clean at the previous version; a caller-owned transaction rolled back by
// the caller leaves no trace; a step issuing its own transaction control is
// refused before it runs. MySQL, which commits DDL implicitly, keeps the
// dirty-flag protocol: the earlier statements stay applied and the ledger is
// dirty. Each subtest starts from an empty database.
func migrateStepRollback(t *testing.T, b Backend) {
	t.Run("CallerTxRollback", func(t *testing.T) {
		f := newMigFixture(t, b)
		if !f.transactional {
			t.Skip("DDL is not transactional: a caller's rollback cannot undo it")
		}
		tx, err := f.db.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := migrate.New(tx, migrate.WithTable(migLedger)).UpTo(f.ctx, migSteps, 1); err != nil || n != 1 {
			t.Fatalf("UpTo in caller tx = %d, %v; want 1", n, err)
		}
		if err := tx.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		if f.exists(t, migLedger) || f.exists(t, "cf_mig_base") {
			t.Fatal("caller rollback left the ledger or the schema change behind")
		}
	})
	t.Run("FailedUpStep", func(t *testing.T) {
		f := newMigFixture(t, b)
		n, err := f.m.Up(f.ctx, migSteps)
		if err == nil || n != 1 {
			t.Fatalf("Up = %d, %v; want 1 applied and an error", n, err)
		}
		v, dirty, err := f.m.Version(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !f.transactional {
			if v != 2 || !dirty || !f.exists(t, "cf_mig_partial") {
				t.Fatalf("Version = %d dirty=%v partial=%v; want the dirty-flag protocol (2, dirty, applied)", v, dirty, f.exists(t, "cf_mig_partial"))
			}
			return
		}
		if v != 1 || dirty {
			t.Fatalf("after a failed step, Version = %d dirty=%v; want 1 clean", v, dirty)
		}
		if f.exists(t, "cf_mig_partial") {
			t.Fatal("the failed step's first statement was not rolled back")
		}
	})
	t.Run("RefusedTxControl", func(t *testing.T) {
		f := newMigFixture(t, b)
		if !f.transactional {
			t.Skip("DDL is not transactional: steps run outside a transaction, so their transaction control is not refused")
		}
		f.upToBase(t)
		ctl := []migrate.Migration{migSteps[0], {Version: 2, Name: "ctl", Up: "CREATE TABLE cf_mig_partial (id BIGINT NOT NULL); COMMIT"}}
		if _, err := f.m.Up(f.ctx, ctl); err == nil || !strings.Contains(err.Error(), "-- liteorm:no-transaction") {
			t.Fatalf("Up with a COMMIT step = %v; want a refusal naming the directive", err)
		}
		if f.exists(t, "cf_mig_partial") {
			t.Fatal("a refused step ran")
		}
	})
	t.Run("FailedDownStep", func(t *testing.T) {
		f := newMigFixture(t, b)
		f.upToBase(t)
		down := []migrate.Migration{{
			Version: 1, Name: "base",
			Up:   migSteps[0].Up,
			Down: "CREATE TABLE cf_mig_down (id BIGINT NOT NULL); DROP TABLE cf_mig_missing",
		}}
		if _, err := f.m.Rollback(f.ctx, down); err == nil {
			t.Fatal("a broken down step should fail")
		}
		v, dirty, err := f.m.Version(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !f.transactional {
			if v != 1 || !dirty || !f.exists(t, "cf_mig_down") {
				t.Fatalf("Version = %d dirty=%v down=%v; want the dirty-flag protocol (1, dirty, applied)", v, dirty, f.exists(t, "cf_mig_down"))
			}
			return
		}
		if v != 1 || dirty {
			t.Fatalf("after a failed down step, Version = %d dirty=%v; want 1 clean", v, dirty)
		}
		if f.exists(t, "cf_mig_down") || !f.exists(t, "cf_mig_base") {
			t.Fatal("the failed down step was not rolled back")
		}
	})
}

// migLedger is the ledger table of the step-rollback scenarios.
const migLedger = "cf_mig_ledger"

// migSteps is a good step followed by one whose second statement fails.
var migSteps = []migrate.Migration{
	{Version: 1, Name: "base", Up: "CREATE TABLE cf_mig_base (id BIGINT NOT NULL)", Down: "DROP TABLE cf_mig_base"},
	{
		Version: 2, Name: "partial",
		Up:   "CREATE TABLE cf_mig_partial (id BIGINT NOT NULL); INSERT INTO cf_mig_missing (id) VALUES (1)",
		Down: "DROP TABLE cf_mig_partial",
	},
}

// migFixture is one step-rollback scenario's database: emptied of the
// scenario's tables before it runs and after, with a Migrator on its ledger.
type migFixture struct {
	ctx           context.Context
	db            *liteorm.DB
	m             *migrate.Migrator
	transactional bool
}

func newMigFixture(t *testing.T, b Backend) *migFixture {
	t.Helper()
	ctx := context.Background()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	drop := func() {
		for _, tbl := range []string{"cf_mig_base", "cf_mig_partial", "cf_mig_down", migLedger} {
			if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
				t.Fatal(err)
			}
		}
	}
	drop()
	t.Cleanup(drop)
	return &migFixture{
		ctx:           ctx,
		db:            db,
		m:             migrate.New(db, migrate.WithTable(migLedger)),
		transactional: db.Dialect().Features().Has(dialect.FeatTransactionalDDL),
	}
}

// exists reports whether tbl exists.
func (f *migFixture) exists(t *testing.T, tbl string) bool {
	t.Helper()
	cols, err := orm.IntrospectColumns(f.ctx, f.db, tbl)
	if err != nil {
		t.Fatal(err)
	}
	return len(cols) > 0
}

// upToBase applies the first step, leaving the ledger clean at version 1.
func (f *migFixture) upToBase(t *testing.T) {
	t.Helper()
	if n, err := f.m.UpTo(f.ctx, migSteps, 1); err != nil || n != 1 {
		t.Fatalf("UpTo(1) = %d, %v; want 1", n, err)
	}
}

// migrateIrreversibleDown checks that a step whose down has no statements is
// irreversible however it was written — an empty down from WritePair, a goose
// Down section holding only comments, a hand-built Migration whose Down is a
// comment — so Rollback and DownTo refuse it and leave the ledger at that step.
func migrateIrreversibleDown(t *testing.T, b Backend) {
	ctx := context.Background()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const ledger = "cf_irr_ledger"
	drop := func(t *testing.T) {
		for _, tbl := range []string{"cf_irr_a", "cf_irr_b", ledger} {
			if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
				t.Fatal(err)
			}
		}
	}
	wantIrreversible := func(t *testing.T, m *migrate.Migrator, err error, version uint64) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "irreversible") {
			t.Fatalf("rolling back past version %d = %v; want the irreversible error", version, err)
		}
		if v, dirty, err := m.Version(ctx); err != nil || v != version || dirty {
			t.Fatalf("Version = %d dirty=%v (%v); want %d clean", v, dirty, err, version)
		}
		cols, err := orm.IntrospectColumns(ctx, db, "cf_irr_a")
		if err != nil || len(cols) == 0 {
			t.Fatalf("the irreversible step's table is gone (%v)", err)
		}
	}

	dir := t.TempDir()
	if _, _, err := migrate.WritePair(dir, 1, "a", "CREATE TABLE cf_irr_a (a INT)", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := migrate.WritePair(dir, 2, "b", "CREATE TABLE cf_irr_b (a INT)", "DROP TABLE cf_irr_b"); err != nil {
		t.Fatal(err)
	}
	written, err := migrate.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	goose, err := migrate.Load(fstest.MapFS{
		"001_a.sql": {Data: []byte("-- +goose Up\nCREATE TABLE cf_irr_a (a INT);\n-- +goose Down\n-- cannot be undone\n\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	built := []migrate.Migration{{Version: 1, Name: "a", Up: "CREATE TABLE cf_irr_a (a INT)", Down: "-- cannot be undone"}}

	for name, migs := range map[string][]migrate.Migration{"WritePair": written, "goose": goose, "built": built} {
		t.Run(name, func(t *testing.T) {
			drop(t)
			t.Cleanup(func() { drop(t) })
			m := migrate.New(db, migrate.WithTable(ledger))
			if _, err := m.Up(ctx, migs); err != nil {
				t.Fatal(err)
			}
			if len(migs) > 1 {
				if _, err := m.Rollback(ctx, migs); err != nil { // the reversible step rolls back
					t.Fatal(err)
				}
			}
			_, err := m.Rollback(ctx, migs)
			wantIrreversible(t, m, err, 1)
			if len(migs) > 1 {
				if _, err := m.Up(ctx, migs); err != nil {
					t.Fatal(err)
				}
			}
			_, err = m.DownTo(ctx, migs, 0)
			wantIrreversible(t, m, err, 1)
		})
	}
}

func migCount(t *testing.T, db *liteorm.DB) int64 {
	t.Helper()
	type cnt struct {
		Total int64 `db:"total"`
	}
	out, err := query.Raw[cnt](context.Background(), db, "SELECT count(*) AS total FROM migdemo")
	if err != nil || len(out) != 1 {
		t.Fatalf("count: %v", err)
	}
	return out[0].Total
}

func queryFinishersAndBulk(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)
	repo := query.NewRepo[User](db)

	// InsertMany: native CopyFrom on Postgres, multi-row VALUES elsewhere.
	batch := []User{
		{Name: "a", Email: "a@x.io", CreatedAt: now()},
		{Name: "b", Email: "b@x.io", CreatedAt: now()},
		{Name: "c", Email: "c@x.io", CreatedAt: now()},
	}
	if err := repo.InsertMany(ctx, batch); err != nil {
		t.Fatalf("InsertMany: %v", err)
	}

	if n, err := query.Select[User](db).Count(ctx); err != nil || n != 3 {
		t.Errorf("Count = %d, %v; want 3", n, err)
	}
	if ex, err := query.Select[User](db).Filter(query.Col[string]("email").Eq("a@x.io")).Exists(ctx); err != nil || !ex {
		t.Errorf("Exists(a) = %v, %v; want true", ex, err)
	}
	if ex, _ := query.Select[User](db).Filter(query.Col[string]("email").Eq("zzz@x.io")).Exists(ctx); ex {
		t.Error("Exists(zzz) = true, want false")
	}

	got, err := query.Select[User](db).Filter(query.Col[string]("name").Eq("b")).First(ctx)
	if err != nil || got.Name != "b" {
		t.Errorf("First(name=b) = %+v, %v", got, err)
	}
	if _, err := query.Select[User](db).Filter(query.Col[string]("name").Eq("nope")).First(ctx); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("First(name=nope) err = %v, want ErrNoRows", err)
	}

	found, err := repo.Find(ctx, query.Col[string]("name").In("a", "c"))
	if err != nil || len(found) != 2 {
		t.Errorf("Find(name in a,c) = %d rows, %v; want 2", len(found), err)
	}

	// A session pinned to one connection keeps the bulk-insert fast path
	// whenever the pool has it, and a backend that declares PoolBulkInserter
	// has it.
	_, poolBulk := db.Querier().(liteorm.BulkInserter)
	if b.PoolBulkInserter && !poolBulk {
		t.Errorf("the %s pool is not a BulkInserter", b.Name)
	}
	err = db.RunPinned(ctx, func(pinned *liteorm.DB) error {
		if _, ok := pinned.Querier().(liteorm.BulkInserter); ok != poolBulk {
			t.Errorf("pinned session BulkInserter = %v, want %v (as the pool)", ok, poolBulk)
		}
		return query.NewRepo[User](pinned).InsertMany(ctx, []User{{Name: "d", Email: "d@x.io", CreatedAt: now()}})
	})
	switch {
	case errors.Is(err, liteorm.ErrNoConnPinning):
	case err != nil:
		t.Errorf("InsertMany on a pinned session: %v", err)
	default:
		if n, err := query.Select[User](db).Count(ctx); err != nil || n != 4 {
			t.Errorf("Count after the pinned InsertMany = %d, %v; want 4", n, err)
		}
	}
}

func crudAndReturning(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)
	repo := query.NewRepo[User](db)

	u := User{Name: "alice", Email: "alice@x.io", CreatedAt: now()}
	if err := repo.Insert(ctx, &u); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if u.ID == 0 {
		t.Fatal("Insert did not set ID via RETURNING")
	}

	got, err := repo.Get(ctx, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "alice" || got.Email != "alice@x.io" {
		t.Errorf("get = %+v", got)
	}

	got.Name = "alice2"
	if err := repo.Update(ctx, &got); err != nil {
		t.Fatalf("update: %v", err)
	}
	if reread, _ := repo.Get(ctx, u.ID); reread.Name != "alice2" {
		t.Errorf("update not persisted: %+v", reread)
	}

	if err := repo.Delete(ctx, u.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := repo.Get(ctx, u.ID); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("Get after delete: got %v, want ErrNoRows", err)
	}
}

func queryAllAndIter(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)
	repo := query.NewRepo[User](db)
	for _, n := range []string{"a", "b", "c"} {
		u := User{Name: n, Email: n + "@x.io", CreatedAt: now()}
		if err := repo.Insert(ctx, &u); err != nil {
			t.Fatal(err)
		}
	}

	all, err := query.Select[User](db).Where("name <> ?", "b").OrderBy(query.OrderExpr("name DESC")).Limit(10).All(ctx)
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	if len(all) != 2 || all[0].Name != "c" || all[1].Name != "a" {
		t.Errorf("all = %v", names(all))
	}

	var seen []string
	for u, err := range query.Select[User](db).OrderBy(query.OrderExpr("name")).Iter(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, u.Name)
		break // early stop
	}
	if len(seen) != 1 || seen[0] != "a" {
		t.Errorf("iter early-stop = %v", seen)
	}
}

func upsertAndUniqueViolation(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)
	repo := query.NewRepo[User](db)

	u := User{Name: "alice", Email: "alice@x.io", CreatedAt: now()}
	if err := repo.Insert(ctx, &u); err != nil {
		t.Fatal(err)
	}

	dup := User{Name: "other", Email: "alice@x.io", CreatedAt: now()}
	if err := repo.Insert(ctx, &dup); !errors.Is(err, liteorm.ErrUnique) {
		t.Fatalf("duplicate insert: got %v, want ErrUnique", err)
	}

	up := User{Name: "alice-updated", Email: "alice@x.io", CreatedAt: now()}
	if err := repo.Upsert(ctx, &up, query.OnConflict("email").DoUpdate("name")); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got, _ := repo.Get(ctx, u.ID); got.Name != "alice-updated" {
		t.Errorf("upsert did not update name: %+v", got)
	}
}

func nestedTxSavepointRollback(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := query.NewRepo[User](tx).Insert(ctx, &User{Name: "keep", Email: "keep@x.io", CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	sp, err := tx.Begin(ctx) // nested = savepoint
	if err != nil {
		t.Fatal(err)
	}
	if err := query.NewRepo[User](sp).Insert(ctx, &User{Name: "drop", Email: "drop@x.io", CreatedAt: now()}); err != nil {
		t.Fatal(err)
	}
	if err := sp.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	all, err := query.Select[User](db).OrderBy(query.OrderExpr("name")).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Name != "keep" {
		t.Errorf("after savepoint rollback, users = %v, want [keep]", names(all))
	}
}

func rawEscapeHatch(t *testing.T, b Backend) {
	ctx := context.Background()
	db := b.setup(t)
	repo := query.NewRepo[User](db)
	for _, n := range []string{"a", "b"} {
		if err := repo.Insert(ctx, &User{Name: n, Email: n + "@x.io", CreatedAt: now()}); err != nil {
			t.Fatal(err)
		}
	}
	type stat struct {
		Total int64 `db:"total"`
	}
	// Raw passes SQL verbatim (the escape hatch owns its dialect), so keep this
	// portable — no bound placeholder, which would differ per dialect.
	out, err := query.Raw[stat](ctx, db, `SELECT count(*) AS total FROM users`)
	if err != nil {
		t.Fatalf("raw: %v", err)
	}
	if len(out) != 1 || out[0].Total != 2 {
		t.Errorf("raw count = %v, want [{2}]", out)
	}
}

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

func names(us []User) []string {
	out := make([]string, len(us))
	for i, u := range us {
		out[i] = u.Name
	}
	return out
}
