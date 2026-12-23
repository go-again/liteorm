package conformance_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// soDoc declares the SQLite-only features: search indexes and a large object.
type soDoc struct {
	ID        int64
	Title     string
	Embedding []float32 `orm:"-"`
	Content   orm.LOB
}

func (soDoc) TableName() string { return "so_docs" }

func (soDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title"), orm.VectorIndex("Embedding", 3)}
}

type countStatements struct{ n atomic.Int64 }

func (c *countStatements) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}
func (c *countStatements) AfterQuery(context.Context, *liteorm.QueryEvent) { c.n.Add(1) }

// TestSQLiteOnlyFeaturesRefuseOtherBackends: search and large objects are
// SQLite-only. On a live Postgres, MySQL, MariaDB or SQL Server session every entry point
// returns sqlite.ErrUnsupportedBackend without sending a statement.
func TestSQLiteOnlyFeaturesRefuseOtherBackends(t *testing.T) {
	ctx := context.Background()
	type server struct {
		id   conformance.BackendID
		env  string
		open func(dsn string, opts ...liteorm.Option) (*liteorm.DB, error)
	}
	servers := []server{
		{conformance.BackendPostgres, "LITEORM_PG_DSN", func(dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return postgres.Open(ctx, dsn, opts...)
		}},
		{conformance.BackendMySQL, "LITEORM_MYSQL_DSN", func(dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return mysql.Open(ctx, dsn, opts...)
		}},
		{conformance.BackendMariaDB, "LITEORM_MARIADB_DSN", func(dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return mysql.Open(ctx, dsn, opts...)
		}},
		{conformance.BackendMSSQL, "LITEORM_MSSQL_DSN", func(dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return mssql.Open(ctx, dsn, opts...)
		}},
	}
	ran := false
	for _, s := range servers {
		dsn := os.Getenv(s.env)
		if dsn == "" {
			continue
		}
		ran = true
		t.Run(string(s.id), func(t *testing.T) {
			counter := &countStatements{}
			db, err := s.open(dsn, liteorm.WithObserver(counter))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			q := []float32{1, 0, 0}
			doc := &soDoc{ID: 1, Content: orm.LOB(1)}
			for name, call := range map[string]func() error{
				"search.FullText": func() error {
					_, err := search.For[soDoc](db).FullText(ctx, search.Term("x"), 3)
					return err
				},
				"search.Vector": func() error { _, err := search.For[soDoc](db).Vector(ctx, q, 3); return err },
				"search.Hybrid": func() error {
					_, err := search.For[soDoc](db).Hybrid(ctx, q, search.Term("x"), 3)
					return err
				},
				"search.NewFullText": func() error { _, err := search.NewFullText(ctx, db, "so_fts"); return err },
			} {
				if err := call(); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
					t.Errorf("%s: err = %v, want sqlite.ErrUnsupportedBackend", name, err)
				}
			}
			for name, call := range map[string]func() error{
				"lob.WriteFrom": func() error {
					_, err := lob.WriteFrom(ctx, db, doc, "Content", strings.NewReader("x"))
					return err
				},
				"lob.ReadAll":    func() error { _, err := lob.ReadAll(ctx, db, doc, "Content"); return err },
				"lob.Size":       func() error { _, err := lob.Size(ctx, db, doc, "Content"); return err },
				"lob.Drop":       func() error { return lob.Drop(ctx, db, doc, "Content") },
				"lob.OpenWriter": func() error { _, err := lob.OpenWriter(ctx, db, doc, "Content"); return err },
				"lob.InTx":       func() error { return lob.InTx(ctx, db, func(*lob.Tx) error { return nil }) },
			} {
				if err := call(); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
					t.Errorf("%s: err = %v, want sqlite.ErrUnsupportedBackend", name, err)
				}
			}
			if n := counter.n.Load(); n != 0 {
				t.Errorf("%d statements were sent to %s", n, s.id)
			}
		})
	}
	if !ran {
		t.Skip("set LITEORM_PG_DSN, LITEORM_MYSQL_DSN, LITEORM_MARIADB_DSN or LITEORM_MSSQL_DSN to run the SQLite-only refusal scenario")
	}
}
