package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The orm write-path scenarios: upserts write the Repo's column set, attaching
// an existing many-to-many link is a no-op that leaves a transaction usable,
// Replace is atomic, batched creates stay under the bind-variable limit, Save
// inserts a new row with a caller-assigned key, and key lookups ignore the
// view's paging.

// WrDoc has a read-only column with a database default and a nullable column.
type WrDoc struct {
	ID    int64
	Slug  string `orm:"slug,unique,size:64"`
	Title string
	Note  *string
	Views int `orm:"views,readonly,default:7"`
}

func (WrDoc) TableName() string { return "wr_docs" }

// WrPost links to tags and labels many-to-many. The label join table carries a
// CHECK constraint the test uses to make an append fail.
type WrPost struct {
	ID     int64
	Title  string
	Tags   []WrTag   `orm:"m2m:wr_post_tags"`
	Labels []WrLabel `orm:"m2m:wr_post_labels"`
}

func (WrPost) TableName() string { return "wr_posts" }

type WrTag struct {
	ID   int64
	Name string
}

func (WrTag) TableName() string { return "wr_tags" }

type WrLabel struct {
	ID   int64
	Name string
}

func (WrLabel) TableName() string { return "wr_labels" }

// wrLabelLimit is the exclusive upper bound the label join table's CHECK puts on
// label keys.
const wrLabelLimit = 1000000

// WrSeat has a composite caller-assigned key.
type WrSeat struct {
	Hall  string `orm:"hall,pk,size:32"`
	Num   int64  `orm:"num,pk"`
	Label string
	Fired []string `orm:"-"`
}

func (WrSeat) TableName() string { return "wr_seats" }

func (s *WrSeat) BeforeCreate(_ context.Context, ev *orm.Event[WrSeat]) error {
	ev.Model.Fired = append(ev.Model.Fired, "BeforeCreate")
	return nil
}

func (s *WrSeat) AfterCreate(_ context.Context, ev *orm.Event[WrSeat]) error {
	ev.Model.Fired = append(ev.Model.Fired, "AfterCreate")
	return nil
}

func (s *WrSeat) BeforeUpdate(_ context.Context, ev *orm.Event[WrSeat]) error {
	ev.Model.Fired = append(ev.Model.Fired, "BeforeUpdate")
	return nil
}

func (s *WrSeat) AfterUpdate(_ context.Context, ev *orm.Event[WrSeat]) error {
	ev.Model.Fired = append(ev.Model.Fired, "AfterUpdate")
	return nil
}

// WrCode has a single caller-assigned integer key.
type WrCode struct {
	ID    int64 `orm:"id,pk,noauto"`
	Label string
}

func (WrCode) TableName() string { return "wr_codes" }

// WrWide has ten caller-assigned columns.
type WrWide struct {
	ID                        int64 `orm:"id,pk,noauto"`
	A, B, C, D, E, F, G, H, J string
}

func (WrWide) TableName() string { return "wr_wides" }

var ormWriteTables = []string{
	"wr_docs", "wr_post_tags", "wr_post_labels", "wr_posts", "wr_tags", "wr_labels",
	"wr_seats", "wr_codes", "wr_wides",
}

func TestORMWritesSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "writes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormWriteScenarios(t, db)
}

func TestORMWritesPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres orm write scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormWriteScenarios(t, db)
}

func TestORMWritesMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL orm write scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormWriteScenarios(t, db)
}

func TestORMWritesMariaDB(t *testing.T) {
	ormWriteScenarios(t, openMariaDB(t))
}

func TestORMWritesMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server orm write scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormWriteScenarios(t, db)
}

func ormWriteScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range ormWriteTables {
		if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	// The label join table is created by hand so it can carry a CHECK; AutoMigrate
	// keeps an existing join table.
	ps, err := orm.SchemaOf[WrPost]()
	if err != nil {
		t.Fatal(err)
	}
	rel := ps.Relations["Labels"]
	if _, err := db.Exec(ctx, fmt.Sprintf(
		"CREATE TABLE wr_post_labels (%[1]s BIGINT NOT NULL, %[2]s BIGINT NOT NULL, PRIMARY KEY (%[1]s, %[2]s), CHECK (%[2]s < %[3]d))",
		rel.OwnerFK, rel.TargetFK, wrLabelLimit)); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{WrDoc{}, WrPost{}, WrTag{}, WrLabel{}, WrSeat{}, WrCode{}, WrWide{}}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("UpsertWritesRepoColumns", func(t *testing.T) { upsertWritesRepoColumns(t, db) })
	t.Run("AttachExistingLinkInTransaction", func(t *testing.T) { attachExistingLinkInTransaction(t, db) })
	t.Run("ManyLinksInOneCall", func(t *testing.T) { manyLinksInOneCall(t, db) })
	t.Run("ReplaceIsAtomic", func(t *testing.T) { replaceIsAtomic(t, db) })
	t.Run("ManyToManyLinkIsAtomic", func(t *testing.T) { manyToManyLinkIsAtomic(t, db) })
	t.Run("CreateInBatchesBindLimit", func(t *testing.T) { createInBatchesBindLimit(t, db) })
	t.Run("SaveAssignedKeys", func(t *testing.T) { saveAssignedKeys(t, db) })
	t.Run("KeyLookupsIgnorePaging", func(t *testing.T) { keyLookupsIgnorePaging(t, db) })
	t.Run("ManyToManyIntegerKeys", func(t *testing.T) { manyToManyIntegerKeys(t, db) })
}

func upsertWritesRepoColumns(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[WrDoc](db)
	keep := "keep"
	d := &WrDoc{Slug: "a", Title: "one", Note: &keep, Views: 99}
	if err := repo.Upsert(ctx, d, query.OnConflict("slug")); err != nil {
		t.Fatalf("upsert insert: %v", err)
	}
	got, err := repo.Filter(query.Col[string]("slug").Eq("a")).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Views != 7 || got.Title != "one" {
		t.Errorf("after insert = %+v, want title one and the database default views 7", got)
	}
	over := "overwrite"
	d2 := &WrDoc{Slug: "a", Title: "two", Note: &over, Views: 99}
	if err := repo.Omit("Note").Upsert(ctx, d2, query.OnConflict("slug")); err != nil {
		t.Fatalf("upsert update: %v", err)
	}
	got, err = repo.Filter(query.Col[string]("slug").Eq("a")).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Views != 7 || got.Title != "two" || got.Note == nil || *got.Note != "keep" {
		t.Errorf("after Omit(Note) upsert = %+v (note %v), want title two, note keep, views 7", got, got.Note)
	}
	if n, err := repo.Count(ctx); err != nil || n != 1 {
		t.Errorf("rows = %d, %v; want 1", n, err)
	}
}

func attachExistingLinkInTransaction(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	p := &WrPost{Title: "p"}
	create(t, db, p)
	tag := &WrTag{Name: "go"}
	create(t, db, tag)
	if err := orm.Attach[WrPost, WrTag](ctx, db, p, "Tags", tag); err != nil {
		t.Fatal(err)
	}
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		if err := orm.Attach[WrPost, WrTag](ctx, tx, p, "Tags", tag); err != nil {
			return fmt.Errorf("attach existing link: %w", err)
		}
		a, err := orm.AssociationOf[WrPost, WrTag](tx, p, "Tags")
		if err != nil {
			return err
		}
		if err := a.Attach(ctx, tag); err != nil {
			return fmt.Errorf("append existing link: %w", err)
		}
		if _, err := orm.NewRepo[WrTag](tx).Count(ctx); err != nil {
			return fmt.Errorf("statement after attach: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := orm.AssociationOf[WrPost, WrTag](db, p, "Tags")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := a.Count(ctx); err != nil || n != 1 {
		t.Errorf("links = %d, %v; want 1", n, err)
	}
}

// manyLinksInOneCall links and unlinks more targets than one statement can bind on some
// backends, one of them linked before and one given twice.
func manyLinksInOneCall(t *testing.T, db *liteorm.DB) {
	ctx := t.Context()
	p := &WrPost{Title: "many links"}
	create(t, db, p)
	rows := make([]*WrTag, 2100)
	for i := range rows {
		rows[i] = &WrTag{Name: fmt.Sprintf("many%d", i)}
	}
	if err := orm.NewRepo[WrTag](db).CreateMany(ctx, rows, 0); err != nil {
		t.Fatal(err)
	}
	// MySQL reports no keys for a multi-row insert.
	read, err := query.Select[WrTag](db).Where("name LIKE ?", "many%").All(ctx)
	if err != nil || len(read) != len(rows) {
		t.Fatalf("read %d tags, %v; want %d", len(read), err, len(rows))
	}
	tags := make([]*WrTag, len(read))
	for i := range read {
		tags[i] = &read[i]
	}
	a, err := orm.AssociationOf[WrPost, WrTag](db, p, "Tags")
	if err != nil {
		t.Fatal(err)
	}
	count := func(what string, want int64) {
		t.Helper()
		if n, err := a.Count(ctx); err != nil || n != want {
			t.Errorf("links after %s = %d, %v; want %d", what, n, err, want)
		}
	}
	if err := a.Attach(ctx, tags[7]); err != nil {
		t.Fatal(err)
	}
	if err := a.Attach(ctx, append(slices.Clone(tags), tags[3])...); err != nil {
		t.Fatal(err)
	}
	count("Attach", 2100)
	if err := a.Detach(ctx, append(slices.Clone(tags[:2000]), tags[3])...); err != nil {
		t.Fatal(err)
	}
	count("Detach", 100)
	if err := a.Replace(ctx, tags[1000:]...); err != nil {
		t.Fatal(err)
	}
	count("Replace", 1100)
}

func replaceIsAtomic(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	p := &WrPost{Title: "labeled"}
	create(t, db, p)
	l1, l2, l3 := &WrLabel{Name: "one"}, &WrLabel{Name: "two"}, &WrLabel{Name: "three"}
	create(t, db, l1, l2, l3)
	a, err := orm.AssociationOf[WrPost, WrLabel](db, p, "Labels")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Attach(ctx, l1, l2); err != nil {
		t.Fatal(err)
	}
	// The second target's key breaks the join table's CHECK, so the append fails
	// after the clear.
	if err := a.Replace(ctx, l3, &WrLabel{ID: wrLabelLimit + 1}); err == nil {
		t.Fatal("Replace with a rejected link succeeded, want an error")
	}
	posts := []WrPost{{ID: p.ID}}
	if err := orm.Load[WrPost, WrLabel](ctx, db, posts, "Labels"); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range posts[0].Labels {
		names = append(names, l.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"one", "two"}) {
		t.Errorf("labels after a failed Replace = %v, want the original [one two]", names)
	}
	if err := a.Replace(ctx, l3); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Count(ctx); err != nil || n != 1 {
		t.Errorf("links after Replace(three) = %d, %v; want 1", n, err)
	}
}

// manyToManyLinkIsAtomic links two labels to a post where the join table rejects
// the second: on a *liteorm.DB, the function Attach and Association.Attach leave no link
// behind, not the first one.
func manyToManyLinkIsAtomic(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	p := &WrPost{Title: "atomic links"}
	create(t, db, p)
	ok := &WrLabel{Name: "accepted"}
	create(t, db, ok)
	rejected := &WrLabel{ID: wrLabelLimit + 1}
	a, err := orm.AssociationOf[WrPost, WrLabel](db, p, "Labels")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		link func() error
	}{
		{"Attach", func() error { return orm.Attach[WrPost, WrLabel](ctx, db, p, "Labels", ok, rejected) }},
		{"Attach", func() error { return a.Attach(ctx, ok, rejected) }},
	} {
		if err := c.link(); err == nil {
			t.Fatalf("%s with a rejected link succeeded, want an error", c.name)
		}
		if n, err := a.Count(ctx); err != nil || n != 0 {
			t.Errorf("links after a failed %s = %d, %v; want 0", c.name, n, err)
		}
	}
}

func createInBatchesBindLimit(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	const rows = 1000
	for _, size := range []int{0, rows} {
		vs := make([]*WrWide, rows)
		for i := range vs {
			vs[i] = &WrWide{ID: int64(size*rows + i + 1), A: "a", J: "j"}
		}
		if err := orm.NewRepo[WrWide](db).CreateMany(ctx, vs, size); err != nil {
			t.Fatalf("CreateMany(%d rows x 10 columns, size %d): %v", rows, size, err)
		}
	}
	if n, err := orm.NewRepo[WrWide](db).Count(ctx); err != nil || n != 2*rows {
		t.Errorf("rows = %d, %v; want %d", n, err, 2*rows)
	}
}

func saveAssignedKeys(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	t.Run("Composite", func(t *testing.T) {
		repo := orm.NewRepo[WrSeat](db)
		s := &WrSeat{Hall: "A", Num: 1, Label: "aisle"}
		if err := repo.Save(ctx, s); err != nil {
			t.Fatalf("Save new: %v", err)
		}
		if !slices.Equal(s.Fired, []string{"BeforeCreate", "AfterCreate"}) {
			t.Errorf("Save new fired %v, want the create hooks only", s.Fired)
		}
		got, err := repo.Get(ctx, "A", int64(1))
		if err != nil || got.Label != "aisle" {
			t.Fatalf("Get after Save new = %+v, %v", got, err)
		}
		s.Label, s.Fired = "window", nil
		if err := repo.Save(ctx, s); err != nil {
			t.Fatalf("Save existing: %v", err)
		}
		if !slices.Equal(s.Fired, []string{"BeforeUpdate", "AfterUpdate"}) {
			t.Errorf("Save existing fired %v, want the update hooks only", s.Fired)
		}
		got, err = repo.Get(ctx, "A", int64(1))
		if err != nil || got.Label != "window" {
			t.Errorf("Get after Save existing = %+v, %v", got, err)
		}
		if n, err := repo.Count(ctx); err != nil || n != 1 {
			t.Errorf("rows = %d, %v; want 1", n, err)
		}
	})
	t.Run("NoAuto", func(t *testing.T) {
		repo := orm.NewRepo[WrCode](db)
		c := &WrCode{ID: 42, Label: "new"}
		if err := repo.Save(ctx, c); err != nil {
			t.Fatalf("Save new: %v", err)
		}
		c.Label = "changed"
		if err := repo.Save(ctx, c); err != nil {
			t.Fatalf("Save existing: %v", err)
		}
		got, err := repo.Get(ctx, int64(42))
		if err != nil || got.Label != "changed" {
			t.Errorf("Get = %+v, %v; want label changed", got, err)
		}
	})
}

func keyLookupsIgnorePaging(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[WrCode](db)
	for i := range 3 {
		if err := repo.Create(ctx, &WrCode{ID: int64(100 + i), Label: fmt.Sprint("p", i)}); err != nil {
			t.Fatal(err)
		}
	}
	paged := repo.Where("label <> ?", "none").Offset(5).Limit(1).OrderBy(query.Desc(query.Col[string]("label")))
	got, err := paged.Get(ctx, int64(101))
	if err != nil || got.ID != 101 {
		t.Errorf("paged view Get = %+v, %v; want row 101", got, err)
	}
	rows, err := paged.GetMany(ctx, int64(100), int64(101), int64(102))
	if err != nil || len(rows) != 3 {
		t.Errorf("paged view GetMany = %d rows, %v; want 3", len(rows), err)
	}
	if _, err := repo.Where("label = ?", "none").Get(ctx, int64(101)); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("filtered view Get of an excluded row: err = %v, want ErrNoRows", err)
	}
}

func manyToManyIntegerKeys(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	p1, p2 := &WrPost{Title: "k1"}, &WrPost{Title: "k2"}
	create(t, db, p1, p2)
	t1, t2 := &WrTag{Name: "k-a"}, &WrTag{Name: "k-b"}
	create(t, db, t1, t2)
	if err := orm.Attach[WrPost, WrTag](ctx, db, p1, "Tags", t1, t2); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach[WrPost, WrTag](ctx, db, p2, "Tags", t2); err != nil {
		t.Fatal(err)
	}
	posts := []WrPost{{ID: p1.ID}, {ID: p2.ID}}
	if err := orm.Load[WrPost, WrTag](ctx, db, posts, "Tags"); err != nil {
		t.Fatal(err)
	}
	if len(posts[0].Tags) != 2 || len(posts[1].Tags) != 1 {
		t.Errorf("tags = %d/%d, want 2/1", len(posts[0].Tags), len(posts[1].Tags))
	}
}

// TestORMWritesMySQLTextProtocol runs the many-to-many load over MySQL's text
// protocol (client-side interpolated parameters), where the driver chooses the
// Go type of each untyped result column.
func TestORMWritesMySQLTextProtocol(t *testing.T) {
	eachMySQLServer(t, textProtocolManyToMany)
}

func textProtocolManyToMany(t *testing.T, dsn string) {
	db := openMySQLServer(t, withDSNOption(dsn, "interpolateParams=true"))
	ctx := context.Background()
	for _, tbl := range []string{"wr_post_tags", "wr_post_labels", "wr_posts", "wr_tags", "wr_labels"} {
		if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{WrPost{}, WrTag{}, WrLabel{}}); err != nil {
		t.Fatal(err)
	}
	manyToManyIntegerKeys(t, db)
}

// WrRegion has a uuid primary key held in a Go string.
type WrRegion struct {
	ID    string `orm:"id,pk,type:uuid"`
	Name  string
	Sites []WrSite `orm:"m2m:wr_region_sites"`
}

func (WrRegion) TableName() string { return "wr_regions" }

type WrSite struct {
	ID   int64
	Name string
}

func (WrSite) TableName() string { return "wr_sites" }

// TestORMWritesPostgresUUIDKeys loads a many-to-many relation whose owner key is
// a uuid column held in a Go string; AutoMigrate gives the join table's owner
// column the key's uuid type.
func TestORMWritesPostgresUUIDKeys(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres uuid-key scenario")
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, tbl := range []string{"wr_region_sites", "wr_regions", "wr_sites"} {
		if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{WrRegion{}, WrSite{}}); err != nil {
		t.Fatal(err)
	}
	rs, err := orm.SchemaOf[WrRegion]()
	if err != nil {
		t.Fatal(err)
	}
	cols, err := orm.IntrospectColumnTypes(ctx, db, "wr_region_sites")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c.Name == rs.Relations["Sites"].OwnerFK && !strings.EqualFold(c.Type, "uuid") {
			t.Errorf("join column %s has type %s, want uuid", c.Name, c.Type)
		}
	}
	r1 := &WrRegion{ID: "6f1c2a52-6a0e-4a3c-9d1e-6d7f0c1b2a01", Name: "north"}
	r2 := &WrRegion{ID: "6f1c2a52-6a0e-4a3c-9d1e-6d7f0c1b2a02", Name: "south"}
	create(t, db, r1, r2)
	s1, s2 := &WrSite{Name: "a"}, &WrSite{Name: "b"}
	create(t, db, s1, s2)
	if err := orm.Attach[WrRegion, WrSite](ctx, db, r1, "Sites", s1, s2); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach[WrRegion, WrSite](ctx, db, r2, "Sites", s2); err != nil {
		t.Fatal(err)
	}
	regions := []WrRegion{{ID: r1.ID}, {ID: r2.ID}}
	if err := orm.Load[WrRegion, WrSite](ctx, db, regions, "Sites"); err != nil {
		t.Fatal(err)
	}
	if len(regions[0].Sites) != 2 || len(regions[1].Sites) != 1 {
		t.Errorf("sites over uuid keys = %d/%d, want 2/1", len(regions[0].Sites), len(regions[1].Sites))
	}
}
