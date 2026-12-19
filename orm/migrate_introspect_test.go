package orm

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// catalogSession is a Session whose catalog reads can be made to fail. A column
// query for a table in tables answers with that table's columns; one for a table
// in failing fails with that error; any other table is absent (no rows). Every
// executed statement is recorded.
type catalogSession struct {
	d       dialect.Dialect
	tables  map[string][]string
	failing map[string]error
	execs   []string
}

func (s *catalogSession) Dialect() dialect.Dialect { return s.d }
func (s *catalogSession) Logger() *slog.Logger     { return slog.New(slog.DiscardHandler) }

func (s *catalogSession) QueryContext(_ context.Context, query string, _ ...any) (liteorm.Rows, error) {
	intro := s.d.(dialect.Introspector)
	for table, err := range s.failing {
		if query == intro.ColumnsQuery(table) {
			return nil, err
		}
	}
	for table, cols := range s.tables {
		if query == intro.ColumnsQuery(table) {
			r := &nameTypeRows{}
			for _, c := range cols {
				r.rows = append(r.rows, [2]string{c, "TEXT"})
			}
			return r, nil
		}
	}
	return &nameTypeRows{}, nil
}

func (s *catalogSession) ExecContext(_ context.Context, query string, _ ...any) (liteorm.Result, error) {
	s.execs = append(s.execs, query)
	return nil, nil
}

// nameTypeRows yields (name, type) string pairs.
type nameTypeRows struct {
	rows [][2]string
	i    int
}

func (r *nameTypeRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *nameTypeRows) Scan(dest ...any) error {
	for k, d := range dest {
		*d.(*string) = r.rows[r.i-1][k]
	}
	return nil
}
func (r *nameTypeRows) Columns() ([]string, error) { return []string{"name", "type"}, nil }
func (r *nameTypeRows) Close() error               { return nil }
func (r *nameTypeRows) Err() error                 { return nil }
func (r *nameTypeRows) Values() ([]any, error) {
	return []any{r.rows[r.i-1][0], r.rows[r.i-1][1]}, nil
}

type catalogTag struct {
	ID   int64
	Name string
}

func (catalogTag) TableName() string { return "catalog_tags" }

type catalogPost struct {
	ID   int64
	Body string
	Tags []catalogTag `orm:"many2many:catalog_post_tags"`
}

func (catalogPost) TableName() string { return "catalog_posts" }

// A failed catalog read is an error, never mistaken for a missing table:
// AutoMigrate returns it, naming the table, before creating anything over it.
func TestAutoMigrateIntrospectionError(t *testing.T) {
	denied := errors.New("permission denied for catalog")
	t.Run("model table", func(t *testing.T) {
		sess := &catalogSession{d: sqlgen.SQLite, failing: map[string]error{"catalog_posts": denied}}
		err := AutoMigrate[catalogPost](context.Background(), sess)
		if !errors.Is(err, denied) || !strings.Contains(err.Error(), "catalog_posts") {
			t.Fatalf("AutoMigrate = %v, want the catalog error naming catalog_posts", err)
		}
		if len(sess.execs) != 0 {
			t.Errorf("statements run after a failed catalog read: %q", sess.execs)
		}
	})
	t.Run("join table", func(t *testing.T) {
		sess := &catalogSession{
			d:       sqlgen.SQLite,
			tables:  map[string][]string{"catalog_posts": {"id", "body"}},
			failing: map[string]error{"catalog_post_tags": denied},
		}
		err := AutoMigrate[catalogPost](context.Background(), sess)
		if !errors.Is(err, denied) || !strings.Contains(err.Error(), "catalog_post_tags") {
			t.Fatalf("AutoMigrate = %v, want the catalog error naming catalog_post_tags", err)
		}
		for _, q := range sess.execs {
			if strings.Contains(q, "catalog_post_tags") {
				t.Errorf("join table touched after a failed catalog read: %s", q)
			}
		}
	})
	t.Run("absent tables are created", func(t *testing.T) {
		sess := &catalogSession{d: sqlgen.SQLite}
		if err := AutoMigrate[catalogPost](context.Background(), sess); err != nil {
			t.Fatal(err)
		}
		var created []string
		for _, q := range sess.execs {
			if strings.HasPrefix(q, "CREATE TABLE") {
				created = append(created, q)
			}
		}
		if len(created) != 2 {
			t.Errorf("CREATE TABLE statements = %q, want the model table and the join table", created)
		}
	})
}
