package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// The orm consistency scenarios: FindInBatches honors the view's paging once,
// a re-run Load replaces stale relations, keyed reads and association writes
// over more keys than one statement can bind, a model of key columns only
// saves twice, CreateInBatches is atomic on a *liteorm.DB, and auto timestamps
// in a nil embedded pointer are stamped.

// OcItem is a plain row for keyset scans.
type OcItem struct {
	ID   int64
	Name string `orm:"name,size:64"`
}

func (OcItem) TableName() string { return "oc_items" }

// OcAuthor has many books, one bio, and many tags.
type OcAuthor struct {
	ID    int64
	Name  string   `orm:"name,size:64"`
	Books []OcBook `orm:"fk:author_id"`
	Bio   *OcBio   `orm:"fk:author_id"`
	Tags  []OcTag  `orm:"m2m:oc_author_tags"`
}

func (OcAuthor) TableName() string { return "oc_authors" }

// OcBook belongs to an author through a nullable key.
type OcBook struct {
	ID       int64
	AuthorID sql.NullInt64 `orm:"author_id"`
	Title    string        `orm:"title,size:64"`
	Author   *OcAuthor     `orm:"fk:author_id"`
}

func (OcBook) TableName() string { return "oc_books" }

type OcBio struct {
	ID       int64
	AuthorID int64  `orm:"author_id"`
	Text     string `orm:"text,size:64"`
}

func (OcBio) TableName() string { return "oc_bios" }

type OcTag struct {
	ID   int64
	Name string `orm:"name,size:64"`
}

func (OcTag) TableName() string { return "oc_tags" }

// OcLink is made of primary-key columns only.
type OcLink struct {
	A     int64    `orm:"a,pk"`
	B     int64    `orm:"b,pk"`
	Fired []string `orm:"-"`
}

func (OcLink) TableName() string { return "oc_links" }

func (l *OcLink) BeforeUpdate(_ context.Context, ev *orm.Event[OcLink]) error {
	ev.Model.Fired = append(ev.Model.Fired, "BeforeUpdate")
	return nil
}

func (l *OcLink) AfterUpdate(_ context.Context, ev *orm.Event[OcLink]) error {
	ev.Model.Fired = append(ev.Model.Fired, "AfterUpdate")
	return nil
}

// OcBatch fails its BeforeCreate hook on the name "boom" and counts its
// AfterCreate hooks.
type OcBatch struct {
	ID   int64
	Name string `orm:"name,unique,size:64"`
}

func (OcBatch) TableName() string { return "oc_batches" }

var ocBatchAfter int

func (b *OcBatch) BeforeCreate(context.Context, *orm.Event[OcBatch]) error {
	if b.Name == "boom" {
		return errOcBoom
	}
	return nil
}

func (b *OcBatch) AfterCreate(context.Context, *orm.Event[OcBatch]) error {
	ocBatchAfter++
	return nil
}

var errOcBoom = errors.New("boom")

// OcStamps is embedded by pointer and carries the auto timestamps.
type OcStamps struct {
	CreatedAt time.Time  `orm:"created_at,autocreatetime"`
	UpdatedAt *time.Time `orm:"updated_at,autoupdatetime"`
}

type OcStamped struct {
	ID   int64
	Name string `orm:"name,size:64"`
	*OcStamps
}

func (OcStamped) TableName() string { return "oc_stamped" }

var ocTables = []string{
	"oc_items", "oc_author_tags", "oc_authors", "oc_books", "oc_bios", "oc_tags",
	"oc_links", "oc_batches", "oc_stamped",
}

func TestORMConsistencySQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "consistency.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormConsistencyScenarios(t, db)
}

func TestORMConsistencyPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres orm consistency scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormConsistencyScenarios(t, db)
}

func TestORMConsistencyMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL orm consistency scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormConsistencyScenarios(t, db)
}

func TestORMConsistencyMariaDB(t *testing.T) {
	ormConsistencyScenarios(t, openMariaDB(t))
}

func TestORMConsistencyMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server orm consistency scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormConsistencyScenarios(t, db)
}

func ormConsistencyScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range ocTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{OcItem{}, OcAuthor{}, OcBook{}, OcBio{}, OcTag{}, OcLink{}, OcBatch{}, OcStamped{}}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("FindInBatchesPaging", func(t *testing.T) { findInBatchesPaging(t, db) })
	t.Run("LoadReplacesStaleRelations", func(t *testing.T) { loadReplacesStaleRelations(t, db) })
	t.Run("ManyKeys", func(t *testing.T) { manyKeys(t, db) })
	t.Run("KeyOnlyModelSave", func(t *testing.T) { keyOnlyModelSave(t, db) })
	t.Run("CreateInBatchesAtomic", func(t *testing.T) { createInBatchesAtomic(t, db) })
	t.Run("NilEmbeddedTimestamps", func(t *testing.T) { nilEmbeddedTimestamps(t, db) })
}

// scanIDs runs FindInBatches on view and returns the keys it saw and the size
// of each batch.
func scanIDs(t *testing.T, view *orm.Repo[OcItem], size int) (ids []int64, sizes []int) {
	t.Helper()
	err := view.FindInBatches(context.Background(), size, func(batch []OcItem) error {
		sizes = append(sizes, len(batch))
		for _, it := range batch {
			ids = append(ids, it.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids, sizes
}

// readBack returns the last n rows of T's table in key order, with the keys a
// backend that reads no multi-row keys back did not set on the inserted values.
func readBack[T any](t *testing.T, db *liteorm.DB, n int) []*T {
	t.Helper()
	rows, err := orm.NewRepo[T](db).OrderBy(query.Desc(query.Col[int64]("id"))).Limit(n).Find(context.Background())
	if err != nil || len(rows) != n {
		t.Fatalf("read back %T: %d rows, %v", rows, len(rows), err)
	}
	out := make([]*T, n)
	for i := range rows {
		out[n-1-i] = &rows[i]
	}
	return out
}

func findInBatchesPaging(t *testing.T, db *liteorm.DB) {
	items := make([]*OcItem, 10)
	for i := range items {
		items[i] = &OcItem{Name: fmt.Sprint("item", i)}
	}
	if err := orm.NewRepo[OcItem](db).CreateInBatches(context.Background(), items, 0); err != nil {
		t.Fatal(err)
	}
	items = readBack[OcItem](t, db, len(items))
	id := func(i int) int64 { return items[i].ID }
	span := func(from, to int) []int64 {
		var out []int64
		for i := from; i < to; i++ {
			out = append(out, id(i))
		}
		return out
	}
	repo := orm.NewRepo[OcItem](db)
	cases := []struct {
		name  string
		view  *orm.Repo[OcItem]
		ids   []int64
		sizes []int
	}{
		{"Offset", repo.Offset(1), span(1, 10), []int{3, 3, 3}},
		{"Limit", repo.Limit(5), span(0, 5), []int{3, 2}},
		{"LimitOnBatchBoundary", repo.Limit(6), span(0, 6), []int{3, 3}},
		{"OffsetLimit", repo.Offset(2).Limit(5), span(2, 7), []int{3, 2}},
		{"FilterOffsetLimit", repo.Where("name <> ?", "item3").Offset(2).Limit(4), []int64{id(2), id(4), id(5), id(6)}, []int{3, 1}},
		{"LimitZero", repo.Limit(0), nil, nil},
		{"OffsetPastEnd", repo.Offset(20), nil, nil},
	}
	for _, c := range cases {
		ids, sizes := scanIDs(t, c.view, 3)
		if !slices.Equal(ids, c.ids) || !slices.Equal(sizes, c.sizes) {
			t.Errorf("%s: ids %v in batches %v, want %v in %v", c.name, ids, sizes, c.ids, c.sizes)
		}
	}
}

func loadReplacesStaleRelations(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	a1, a2 := &OcAuthor{Name: "a1"}, &OcAuthor{Name: "a2"}
	create(t, db, a1, a2)
	b1 := &OcBook{Title: "b1", AuthorID: sql.NullInt64{Int64: a1.ID, Valid: true}}
	b2 := &OcBook{Title: "b2", AuthorID: sql.NullInt64{Int64: a2.ID, Valid: true}}
	create(t, db, b1, b2)
	bio := &OcBio{AuthorID: a1.ID, Text: "bio"}
	create(t, db, bio)
	tag := &OcTag{Name: "t"}
	create(t, db, tag)
	if err := orm.Attach[OcAuthor, OcTag](ctx, db, "Tags", a1, tag); err != nil {
		t.Fatal(err)
	}

	authors := []OcAuthor{{ID: a1.ID}, {ID: a2.ID}}
	books := []OcBook{*b1, *b2}
	load := func() {
		t.Helper()
		for _, f := range []func() error{
			func() error { return orm.Load[OcAuthor, OcBook](ctx, db, authors, "Books") },
			func() error { return orm.Load[OcAuthor, OcBio](ctx, db, authors, "Bio") },
			func() error { return orm.Load[OcAuthor, OcTag](ctx, db, authors, "Tags") },
			func() error { return orm.LoadPath(ctx, db, books, "Author") },
		} {
			if err := f(); err != nil {
				t.Fatal(err)
			}
		}
	}
	load()
	if len(authors[0].Books) != 1 || authors[0].Bio == nil || len(authors[0].Tags) != 1 || books[0].Author == nil || books[1].Author == nil {
		t.Fatalf("first load: %+v / %+v", authors, books)
	}

	// Remove every related row, and break both books' links: one to a missing
	// author, one to NULL.
	if err := orm.NewRepo[OcBook](db).ForceDelete(ctx, b1); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[OcBio](db).ForceDelete(ctx, bio); err != nil {
		t.Fatal(err)
	}
	if err := orm.Detach[OcAuthor, OcTag](ctx, db, "Tags", a1, tag); err != nil {
		t.Fatal(err)
	}
	books[0].AuthorID = sql.NullInt64{Int64: a2.ID + 1000, Valid: true}
	books[1].AuthorID = sql.NullInt64{}
	load()
	if len(authors[0].Books) != 0 || authors[0].Bio != nil || len(authors[0].Tags) != 0 {
		t.Errorf("reload kept stale relations on author 1: books %v, bio %v, tags %v", authors[0].Books, authors[0].Bio, authors[0].Tags)
	}
	if len(authors[1].Books) != 1 {
		t.Errorf("reload: author 2 has %d books, want 1", len(authors[1].Books))
	}
	if books[0].Author != nil || books[1].Author != nil {
		t.Errorf("reload kept stale authors: %v / %v", books[0].Author, books[1].Author)
	}
}

// ocManyKeys is above every backend's bind-variable limit for one statement
// (SQL Server accepts 2100 parameters).
const ocManyKeys = 2500

func manyKeys(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	authors := make([]*OcAuthor, ocManyKeys)
	for i := range authors {
		authors[i] = &OcAuthor{Name: fmt.Sprint("many", i)}
	}
	if err := orm.NewRepo[OcAuthor](db).CreateInBatches(ctx, authors, 0); err != nil {
		t.Fatal(err)
	}
	authors = readBack[OcAuthor](t, db, ocManyKeys)
	keys := make([]any, len(authors))
	parents := make([]OcAuthor, len(authors))
	for i, a := range authors {
		keys[i] = a.ID
		parents[i] = OcAuthor{ID: a.ID}
	}
	got, err := orm.NewRepo[OcAuthor](db).GetByKeys(ctx, keys...)
	if err != nil || len(got) != ocManyKeys {
		t.Fatalf("GetByKeys(%d keys) = %d rows, %v", ocManyKeys, len(got), err)
	}

	books := make([]*OcBook, ocManyKeys)
	for i := range books {
		books[i] = &OcBook{Title: fmt.Sprint("many", i), AuthorID: sql.NullInt64{Int64: authors[i].ID, Valid: true}}
	}
	if err := orm.NewRepo[OcBook](db).CreateInBatches(ctx, books, 0); err != nil {
		t.Fatal(err)
	}
	books = readBack[OcBook](t, db, ocManyKeys)
	if err := orm.Load[OcAuthor, OcBook](ctx, db, parents, "Books"); err != nil {
		t.Fatalf("Load over %d parents: %v", ocManyKeys, err)
	}
	for i, p := range parents {
		if len(p.Books) != 1 || p.Books[0].ID != books[i].ID {
			t.Fatalf("parent %d books = %v, want book %d", i, p.Books, books[i].ID)
		}
	}
	if err := orm.Load[OcAuthor, OcTag](ctx, db, parents, "Tags"); err != nil {
		t.Fatalf("many-to-many Load over %d parents: %v", ocManyKeys, err)
	}

	a, err := orm.Assoc[OcAuthor, OcBook](db, "Books", authors[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append(ctx, books...); err != nil {
		t.Fatalf("Append %d targets: %v", ocManyKeys, err)
	}
	if n, err := a.Count(ctx); err != nil || n != ocManyKeys {
		t.Errorf("after Append: %d books, %v; want %d", n, err, ocManyKeys)
	}
	if err := a.Delete(ctx, books...); err != nil {
		t.Fatalf("Delete %d targets: %v", ocManyKeys, err)
	}
	if n, err := a.Count(ctx); err != nil || n != 0 {
		t.Errorf("after Delete: %d books, %v; want 0", n, err)
	}
}

func keyOnlyModelSave(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[OcLink](db)
	l := &OcLink{A: 1, B: 2}
	if err := repo.Save(ctx, l); err != nil {
		t.Fatalf("Save new: %v", err)
	}
	if err := repo.Save(ctx, l); err != nil {
		t.Fatalf("Save existing: %v", err)
	}
	if !slices.Equal(l.Fired, []string{"BeforeUpdate", "AfterUpdate"}) {
		t.Errorf("Save existing fired %v, want the update hooks", l.Fired)
	}
	if err := repo.Update(ctx, l); err != nil {
		t.Errorf("Update existing: %v", err)
	}
	if err := repo.Update(ctx, &OcLink{A: 9, B: 9}); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("Update missing: err = %v, want ErrNoRows", err)
	}
	if n, err := repo.Count(ctx); err != nil || n != 1 {
		t.Errorf("rows = %d, %v; want 1", n, err)
	}
}

func createInBatchesAtomic(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[OcBatch](db)
	count := func() int64 {
		t.Helper()
		n, err := repo.Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	batch := func(names ...string) []*OcBatch {
		out := make([]*OcBatch, len(names))
		for i, n := range names {
			out[i] = &OcBatch{Name: n}
		}
		return out
	}

	t.Run("HookError", func(t *testing.T) {
		vs := batch("h1", "h2", "h3", "boom", "h5")
		if err := repo.CreateInBatches(ctx, vs, 2); !errors.Is(err, errOcBoom) {
			t.Fatalf("err = %v, want the hook's error", err)
		}
		if n := count(); n != 0 {
			t.Errorf("%d rows written, want none", n)
		}
		for i, v := range vs {
			if v.ID != 0 {
				t.Errorf("element %d keeps key %d of a rolled-back row", i, v.ID)
			}
		}
	})
	t.Run("DatabaseError", func(t *testing.T) {
		if err := repo.Create(ctx, &OcBatch{Name: "taken"}); err != nil {
			t.Fatal(err)
		}
		if err := repo.CreateInBatches(ctx, batch("d1", "d2", "d3", "taken"), 2); !errors.Is(err, liteorm.ErrUnique) {
			t.Fatalf("err = %v, want a unique violation", err)
		}
		if n := count(); n != 1 {
			t.Errorf("%d rows, want only the pre-existing one", n)
		}
	})
	t.Run("CallerTransaction", func(t *testing.T) {
		before := count()
		ocBatchAfter = 0
		err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			if err := orm.NewRepo[OcBatch](tx).CreateInBatches(ctx, batch("t1", "t2", "t3"), 2); err != nil {
				return err
			}
			n, err := orm.NewRepo[OcBatch](tx).Count(ctx)
			if err != nil || n != before+3 {
				t.Errorf("inside the transaction: %d rows, %v; want %d", n, err, before+3)
			}
			return errOcBoom
		})
		if !errors.Is(err, errOcBoom) {
			t.Fatalf("err = %v", err)
		}
		if ocBatchAfter != 3 {
			t.Errorf("AfterCreate ran %d times, want 3", ocBatchAfter)
		}
		if n := count(); n != before {
			t.Errorf("%d rows after the caller rolled back, want %d", n, before)
		}
	})
	t.Run("Success", func(t *testing.T) {
		before := count()
		vs := batch("s1", "s2", "s3", "s4", "s5")
		if err := repo.CreateInBatches(ctx, vs, 2); err != nil {
			t.Fatal(err)
		}
		if n := count(); n != before+5 {
			t.Errorf("%d rows, want %d", n, before+5)
		}
	})
}

func nilEmbeddedTimestamps(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	repo := orm.NewRepo[OcStamped](db)
	v := &OcStamped{Name: "n"}
	if err := repo.Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.OcStamps == nil || got.CreatedAt.IsZero() || got.UpdatedAt == nil {
		t.Errorf("read back %+v, want both stamps", got.OcStamps)
	}
}
