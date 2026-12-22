package search_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// stmtCounter is an Observer counting the statements a session runs.
type stmtCounter struct{ n atomic.Int64 }

func (c *stmtCounter) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}
func (c *stmtCounter) AfterQuery(context.Context, *liteorm.QueryEvent) { c.n.Add(1) }

// seedArticles migrates article and writes three rows into db.
func seedArticles(t *testing.T, db liteorm.Session) {
	t.Helper()
	ctx := context.Background()
	if err := orm.AutoMigrate[article](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := orm.NewRepo[article](db)
	for _, a := range []*article{
		{Title: "quick brown fox", Body: "the fox jumps", Embedding: []float32{1, 0, 0}},
		{Title: "lazy dog", Body: "the dog sleeps", Embedding: []float32{0, 1, 0}},
		{Title: "fox meets dog", Body: "a fox and a dog", Embedding: []float32{0.7, 0.7, 0}},
	} {
		if err := repo.Create(ctx, a); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
}

func openLocal(t *testing.T, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "local.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openRemote(t *testing.T, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.WrapDB(sdb, opts...)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestSearch_NonPositiveK: every search entry point taking k rejects k <= 0 with
// a search error before running anything, on local and remote sessions.
func TestSearch_NonPositiveK(t *testing.T) {
	ctx := context.Background()
	q := []float32{1, 0, 0}
	typed := func(db *liteorm.DB) map[string]func(k int) error {
		return map[string]func(k int) error{
			"For.Vector": func(k int) error {
				_, err := search.For[article](db).Vector(ctx, q, k)
				return err
			},
			"For.FullText": func(k int) error {
				_, err := search.For[article](db).FullText(ctx, search.Term("fox"), k)
				return err
			},
			"For.Hybrid": func(k int) error {
				_, err := search.For[article](db).Hybrid(ctx, q, search.Term("fox"), k)
				return err
			},
		}
	}
	check := func(t *testing.T, calls map[string]func(k int) error, counter *stmtCounter) {
		t.Helper()
		for name, call := range calls {
			for _, k := range []int{0, -1} {
				before := counter.n.Load()
				err := call(k)
				if err == nil || !strings.HasPrefix(err.Error(), "search:") || !strings.Contains(err.Error(), "k") {
					t.Errorf("%s(k=%d): err = %v, want a search: error about k", name, k, err)
				}
				if ran := counter.n.Load() - before; ran != 0 {
					t.Errorf("%s(k=%d) ran %d statements before rejecting k", name, k, ran)
				}
			}
		}
	}

	t.Run("local", func(t *testing.T) {
		counter := &stmtCounter{}
		db := openLocal(t, liteorm.WithObserver(counter))
		seedArticles(t, db)
		calls := typed(db)
		v, err := search.NewVector(ctx, db, "low_vec", 3, search.L2)
		if err != nil {
			t.Fatal(err)
		}
		f, err := search.NewFullText(ctx, db, "low_fts")
		if err != nil {
			t.Fatal(err)
		}
		_ = v.Add(ctx, 1, q)
		_ = f.Add(ctx, 1, "fox")
		calls["Vector.Search"] = func(k int) error { _, err := v.Search(ctx, q, k); return err }
		calls["Vector.SearchScored"] = func(k int) error { _, err := v.SearchScored(ctx, q, k); return err }
		calls["FullText.Search"] = func(k int) error { _, err := f.Search(ctx, search.Term("fox"), k); return err }
		calls["FullText.SearchScored"] = func(k int) error {
			_, err := f.SearchScored(ctx, search.Term("fox"), k)
			return err
		}
		calls["Hybrid"] = func(k int) error { _, err := search.Hybrid(ctx, v, f, q, search.Term("fox"), k); return err }
		check(t, calls, counter)
	})
	t.Run("remote", func(t *testing.T) {
		counter := &stmtCounter{}
		db := openRemote(t, liteorm.WithObserver(counter))
		seedArticles(t, db)
		check(t, typed(db), counter)
	})
}

// TestSearch_RemoteRuns: the typed searches run as SQL over a remote session.
func TestSearch_RemoteRuns(t *testing.T) {
	ctx := context.Background()
	db := openRemote(t)
	seedArticles(t, db)
	s := search.For[article](db)
	if hits, err := s.FullText(ctx, search.Term("lazy"), 5); err != nil || len(hits) != 1 || hits[0].Model.ID != 2 {
		t.Fatalf("remote FullText = %v, %v; want [2]", hits, err)
	}
	if hits, err := s.Vector(ctx, []float32{1, 0, 0}, 1); err != nil || len(hits) != 1 || hits[0].Model.ID != 1 {
		t.Fatalf("remote Vector = %v, %v; want [1]", hits, err)
	}
	if hits, err := s.Hybrid(ctx, []float32{0, 1, 0}, search.Term("dog"), 5); err != nil || !slices.Contains(ids(hits), 2) {
		t.Fatalf("remote Hybrid = %v, %v; want to include 2", hits, err)
	}
	if err := search.Rebuild[article](ctx, db); err != nil {
		t.Fatalf("remote Rebuild: %v", err)
	}
	if hits, err := s.FullText(ctx, search.Term("lazy"), 5); err != nil || len(hits) != 1 || hits[0].Model.ID != 2 {
		t.Fatalf("remote FullText after Rebuild = %v, %v; want [2]", hits, err)
	}
}

// fakeQuerier is a backend that records statements and fails them.
type fakeQuerier struct{ n atomic.Int64 }

func (f *fakeQuerier) QueryContext(context.Context, string, ...any) (liteorm.Rows, error) {
	f.n.Add(1)
	return nil, errors.New("fake: no database")
}

func (f *fakeQuerier) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	f.n.Add(1)
	return nil, errors.New("fake: no database")
}

// TestSearch_NonSQLiteUnsupported: a session on another dialect is refused with
// ErrUnsupportedBackend, without sending it SQLite search SQL.
func TestSearch_NonSQLiteUnsupported(t *testing.T) {
	ctx := context.Background()
	for _, d := range []struct {
		name string
		db   *liteorm.DB
	}{
		{"postgres", liteorm.New(&fakeQuerier{}, sqlgen.Postgres)},
		{"mysql", liteorm.New(&fakeQuerier{}, sqlgen.MySQL)},
		{"sqlserver", liteorm.New(&fakeQuerier{}, sqlgen.MSSQL)},
	} {
		fq := d.db.Querier().(*fakeQuerier)
		s := search.For[article](d.db)
		for name, call := range map[string]func() error{
			"FullText": func() error { _, err := s.FullText(ctx, search.Term("fox"), 3); return err },
			"Vector":   func() error { _, err := s.Vector(ctx, []float32{1, 0, 0}, 3); return err },
			"Hybrid":   func() error { _, err := s.Hybrid(ctx, []float32{1, 0, 0}, search.Term("fox"), 3); return err },
			"Rebuild":  func() error { return search.Rebuild[article](ctx, d.db) },
		} {
			if err := call(); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
				t.Errorf("%s %s: err = %v, want ErrUnsupportedBackend", d.name, name, err)
			}
		}
		if n := fq.n.Load(); n != 0 {
			t.Errorf("%s: %d statements sent to a non-SQLite backend", d.name, n)
		}
	}
}

// TestSearch_TransactionAndPinnedSessions: a local transaction (also under
// TransactionRetry) and a pinned session search through SQL on the same database.
func TestSearch_TransactionAndPinnedSessions(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	seedArticles(t, db)
	if err := liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{}, func(tx *liteorm.BoundTx) error {
		hits, err := search.For[article](tx).FullText(ctx, search.Term("lazy"), 5)
		if err != nil {
			return err
		}
		if len(hits) != 1 || hits[0].Model.ID != 2 {
			return fmt.Errorf("FullText in transaction = %v, want [2]", ids(hits))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bound, _, release, err := sqlite.Pin(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	hits, err := search.For[article](bound).Vector(ctx, []float32{1, 0, 0}, 1)
	if err != nil || len(hits) != 1 || hits[0].Model.ID != 1 {
		t.Fatalf("Vector on pinned session = %v, %v; want [1]", hits, err)
	}
}

// twoText declares two full-text indexes and one vector index.
type twoText struct {
	ID        int64
	Title     string
	Body      string
	Embedding []float32 `orm:"-"`
}

func (twoText) TableName() string { return "two_texts" }

func (twoText) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title").WithName("two_texts_title_fts"),
		orm.FullTextIndex("Body").WithName("two_texts_body_fts"),
		orm.VectorIndex("Embedding", 3).WithMetric(orm.L2),
	}
}

// TestHybrid_FieldPicksSoleIndexOfOtherKind: Field names the full-text index to
// use; the vector side, whose only index does not cover that field, uses that sole
// index. Without Field the two full-text indexes stay ambiguous.
func TestHybrid_FieldPicksSoleIndexOfOtherKind(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	if err := orm.AutoMigrate[twoText](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[twoText](db)
	for _, d := range []*twoText{
		{Title: "zebra", Body: "plain words", Embedding: []float32{1, 0, 0}},
		{Title: "plain title", Body: "zebra crossing", Embedding: []float32{0, 1, 0}},
	} {
		if err := repo.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// "zebra" is in row 1's Title and row 2's Body; the query vector is far from
	// row 2, so row 2 can only rank first through the Body full-text index.
	hits, err := search.For[twoText](db).Field("Body").Hybrid(ctx, []float32{1, 0, 0}, search.Term("crossing"), 5)
	if err != nil {
		t.Fatalf("Field(Body).Hybrid: %v", err)
	}
	got := make([]int64, len(hits))
	for i, h := range hits {
		got[i] = h.Model.ID
	}
	if !slices.Contains(got, 2) {
		t.Fatalf("Field(Body).Hybrid = %v, want the Body match 2", got)
	}

	if _, err := search.For[twoText](db).Hybrid(ctx, []float32{1, 0, 0}, search.Term("zebra"), 5); err == nil {
		t.Fatal("Hybrid without Field on two full-text indexes should be ambiguous")
	}
	if _, err := search.For[twoText](db).Field("Embedding").Hybrid(ctx, []float32{1, 0, 0}, search.Term("zebra"), 5); err == nil {
		t.Fatal("Field naming the vector field leaves the two full-text indexes ambiguous")
	}
	_, err = search.For[twoText](db).Field("Body").Vector(ctx, []float32{1, 0, 0}, 5)
	if want := `search: no matching index: search_test.twoText has no vector index on field "Body"`; !errors.Is(err, search.ErrNoIndex) || err.Error() != want {
		t.Fatalf("Field(Body).Vector = %v, want %q (no fallback to the vector index)", err, want)
	}
}

// TestFullText_LimitsToK: with more matches than k, a full-text search returns
// exactly the k best-ranked hits, in rank order.
func TestFullText_LimitsToK(t *testing.T) {
	ctx := context.Background()
	db := openLocal(t)
	f, err := search.NewFullText(ctx, db, "many_fts")
	if err != nil {
		t.Fatal(err)
	}
	// Shorter documents rank higher under BM25 for the same single term.
	for i := range 20 {
		if err := f.Add(ctx, int64(i+1), "needle"+strings.Repeat(" hay", i)); err != nil {
			t.Fatal(err)
		}
	}
	all, err := f.SearchScored(ctx, search.Term("needle"), 100)
	if err != nil || len(all) != 20 {
		t.Fatalf("all hits = %d, %v", len(all), err)
	}
	top, err := f.SearchScored(ctx, search.Term("needle"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 5 || !slices.Equal(top, all[:5]) {
		t.Fatalf("top 5 = %v, want %v", top, all[:5])
	}
	keys, err := f.Search(ctx, search.Term("needle"), 3)
	if err != nil || !slices.Equal(keys, []int64{1, 2, 3}) {
		t.Fatalf("Search k=3 = %v, %v; want [1 2 3]", keys, err)
	}
}
