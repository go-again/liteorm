package conformance_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The orm coverage scenarios: Restore stamps an autoupdatetime column, a
// has-many relation promoted from an unexported anonymous embed loads and
// appends, and a many-to-many owner keyed by a time loads its children.

// CvStamp is a soft-delete model with an autoupdatetime column.
type CvStamp struct {
	ID        int64
	Name      string
	UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (CvStamp) TableName() string { return "cv_stamps" }

// cvOwnerBase is an unexported base struct carrying the key and a has-many
// relation, both promoted into CvOwner.
type cvOwnerBase struct {
	ID    int64
	Notes []CvNote
}

type CvOwner struct {
	cvOwnerBase
	Name string
}

func (CvOwner) TableName() string { return "cv_owners" }

type CvNote struct {
	ID        int64
	CvOwnerID int64 `orm:"cv_owner_id"`
	Body      string
}

func (CvNote) TableName() string { return "cv_notes" }

// CvEvent is a many-to-many owner whose primary key is a time.
type CvEvent struct {
	At   time.Time `orm:"at,pk"`
	Name string
	Tags []CvTag `orm:"m2m:cv_event_tags"`
}

func (CvEvent) TableName() string { return "cv_events" }

type CvTag struct {
	ID   int64
	Name string
}

func (CvTag) TableName() string { return "cv_tags" }

var ormCoverageTables = []string{"cv_stamps", "cv_notes", "cv_owners", "cv_event_tags", "cv_events", "cv_tags"}

func TestORMCoverageSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "coverage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormCoverageScenarios(t, db)
}

func TestORMCoveragePostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres orm coverage scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormCoverageScenarios(t, db)
}

func TestORMCoverageMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL orm coverage scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormCoverageScenarios(t, db)
}

func TestORMCoverageMariaDB(t *testing.T) {
	ormCoverageScenarios(t, openMariaDB(t))
}

func TestORMCoverageMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server orm coverage scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormCoverageScenarios(t, db)
}

func ormCoverageScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range ormCoverageTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{CvStamp{}, CvOwner{}, CvNote{}, CvEvent{}, CvTag{}}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("RestoreStampsUpdatedAt", func(t *testing.T) { restoreStampsUpdatedAt(t, db) })
	t.Run("EmbeddedHasMany", func(t *testing.T) { embeddedHasMany(t, db) })
	t.Run("ManyToManyTimeKey", func(t *testing.T) { manyToManyTimeKey(t, db) })
}

func restoreStampsUpdatedAt(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[CvStamp](db)
	v := &CvStamp{Name: "s"}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, v); err != nil {
		t.Fatal(err)
	}
	deleted, err := repo.OnlyDeleted().Get(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Wait past the coarsest column precision (whole seconds) so a stamp is
	// visible as a later value.
	time.Sleep(1100 * time.Millisecond)
	if err := repo.Restore(ctx, v); err != nil {
		t.Fatal(err)
	}
	restored, err := repo.Get(ctx, v.ID)
	if err != nil {
		t.Fatalf("restored row is not live: %v", err)
	}
	if !restored.UpdatedAt.After(deleted.UpdatedAt) {
		t.Errorf("updated_at after Restore = %v, want later than %v (after Delete)", restored.UpdatedAt, deleted.UpdatedAt)
	}
	if restored.DeletedAt.Valid {
		t.Errorf("deleted_at after Restore = %v, want NULL", restored.DeletedAt)
	}
}

func embeddedHasMany(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	a, b := &CvOwner{Name: "a"}, &CvOwner{Name: "b"}
	create(t, db, a, b)
	if a.ID == 0 || b.ID == 0 {
		t.Fatalf("keys not read back into the embedded ID: %d, %d", a.ID, b.ID)
	}
	a1, a2, b1 := &CvNote{Body: "a1"}, &CvNote{Body: "a2"}, &CvNote{Body: "b1"}
	create(t, db, a1, a2, b1)
	notesA := assoc[CvOwner, CvNote](t, db, "Notes", a)
	if err := notesA.Append(ctx, a1, a2); err != nil {
		t.Fatal(err)
	}
	if err := assoc[CvOwner, CvNote](t, db, "Notes", b).Append(ctx, b1); err != nil {
		t.Fatal(err)
	}
	if a1.CvOwnerID != a.ID || b1.CvOwnerID != b.ID {
		t.Errorf("in-memory owner keys = %d, %d; want %d, %d", a1.CvOwnerID, b1.CvOwnerID, a.ID, b.ID)
	}
	owners, err := orm.NewRepo[CvOwner](db).OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[CvOwner, CvNote](ctx, db, owners, "Notes"); err != nil {
		t.Fatal(err)
	}
	if len(owners) != 2 || len(owners[0].Notes) != 2 || len(owners[1].Notes) != 1 {
		t.Fatalf("notes per owner = %v, want 2 and 1", noteCounts(owners))
	}
	for _, n := range owners[0].Notes {
		if n.CvOwnerID != a.ID {
			t.Errorf("note %q owner = %d, want %d", n.Body, n.CvOwnerID, a.ID)
		}
	}
	if n, err := notesA.Count(ctx); err != nil || n != 2 {
		t.Errorf("Count = %d, %v; want 2", n, err)
	}
}

func noteCounts(owners []CvOwner) []int {
	out := make([]int, len(owners))
	for i, o := range owners {
		out[i] = len(o.Notes)
	}
	return out
}

func manyToManyTimeKey(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	e1, e2 := &CvEvent{At: base, Name: "e1"}, &CvEvent{At: base.Add(time.Hour), Name: "e2"}
	create(t, db, e1, e2)
	t1, t2 := &CvTag{Name: "t1"}, &CvTag{Name: "t2"}
	create(t, db, t1, t2)
	if err := orm.Attach[CvEvent, CvTag](ctx, db, "Tags", e1, t1, t2); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach[CvEvent, CvTag](ctx, db, "Tags", e2, t2); err != nil {
		t.Fatal(err)
	}
	events, err := orm.NewRepo[CvEvent](db).OrderBy(query.Asc(query.Col[time.Time]("at"))).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[CvEvent, CvTag](ctx, db, events, "Tags"); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || len(events[0].Tags) != 2 || len(events[1].Tags) != 1 {
		got := []int{}
		for _, e := range events {
			got = append(got, len(e.Tags))
		}
		t.Fatalf("tags per event = %v, want 2 and 1", got)
	}
	// A freshly built owner slice (keys as the caller holds them) matches too.
	fresh := []CvEvent{{At: base}, {At: base.Add(time.Hour)}}
	if err := orm.Load[CvEvent, CvTag](ctx, db, fresh, "Tags"); err != nil {
		t.Fatal(err)
	}
	if len(fresh[0].Tags) != 2 || len(fresh[1].Tags) != 1 {
		t.Errorf("tags per caller-built event = %d/%d, want 2/1", len(fresh[0].Tags), len(fresh[1].Tags))
	}
	if n, err := assoc[CvEvent, CvTag](t, db, "Tags", e1).Count(ctx); err != nil || n != 2 {
		t.Errorf("Count = %d, %v; want 2", n, err)
	}
}

func assoc[P, C any](t *testing.T, db *liteorm.DB, field string, owner *P) *orm.Association[P, C] {
	t.Helper()
	a, err := orm.Assoc[P, C](db, field, owner)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
