package orm

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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

type catalogNote struct {
	ID      int64
	Body    string       `orm:"body,index"`
	TLSMode string       `orm:"tls_mode"`
	Tags    []catalogTag `orm:"many2many:catalog_note_tags"`
}

func (catalogNote) TableName() string { return "catalog_notes" }

type catalogMulti struct {
	ID     int64
	Tags   []catalogTag `orm:"many2many:catalog_multi_tags"`
	Labels []catalogTag `orm:"many2many:catalog_multi_labels"`
	Bags   []catalogTag `orm:"many2many:catalog_multi_bags"`
}

type catalogNoteNative struct {
	ID      int64
	TLSMode string
}

func (catalogNoteNative) TableName() string { return "catalog_notes" }

// AutoMigrate creates an absent table with its indexes, or adds the missing
// columns and indexes to an existing one, and then creates absent junction
// tables, in that order. A column the table holds under its other naming stops
// it before any statement runs.
func TestAutoMigrateStatementOrder(t *testing.T) {
	ctx := context.Background()
	t.Run("absent table", func(t *testing.T) {
		sess := &catalogSession{d: sqlgen.SQLite}
		if err := AutoMigrate[catalogNote](ctx, sess); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"CREATE TABLE \"catalog_notes\" (\n  \"id\" INTEGER PRIMARY KEY AUTOINCREMENT,\n  \"body\" TEXT,\n  \"tls_mode\" TEXT\n)",
			`CREATE INDEX "ix_catalog_notes_body" ON "catalog_notes" ("body")`,
			"CREATE TABLE \"catalog_note_tags\" (\n  \"catalog_note_id\" INTEGER NOT NULL,\n  \"catalog_tag_id\" INTEGER NOT NULL,\n  PRIMARY KEY (\"catalog_note_id\", \"catalog_tag_id\")\n)",
		}
		if !slices.Equal(sess.execs, want) {
			t.Errorf("statements:\n%s\nwant\n%s", strings.Join(sess.execs, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("existing table", func(t *testing.T) {
		sess := &catalogSession{d: sqlgen.SQLite, tables: map[string][]string{
			"catalog_notes":     {"id"},
			"catalog_note_tags": {"catalog_note_id", "catalog_tag_id"},
		}}
		if err := AutoMigrate[catalogNote](ctx, sess); err != nil {
			t.Fatal(err)
		}
		want := []string{
			`ALTER TABLE "catalog_notes" ADD COLUMN "body" TEXT`,
			`ALTER TABLE "catalog_notes" ADD COLUMN "tls_mode" TEXT`,
			`CREATE INDEX "ix_catalog_notes_body" ON "catalog_notes" ("body")`,
		}
		if !slices.Equal(sess.execs, want) {
			t.Errorf("statements:\n%s\nwant\n%s", strings.Join(sess.execs, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("junction tables by field name", func(t *testing.T) {
		for range 20 {
			sess := &catalogSession{d: sqlgen.SQLite, tables: map[string][]string{"catalog_multi": {"id"}}}
			if err := AutoMigrate[catalogMulti](ctx, sess); err != nil {
				t.Fatal(err)
			}
			var tables []string
			for _, q := range sess.execs {
				if name, ok := strings.CutPrefix(q, `CREATE TABLE "`); ok {
					tables = append(tables, name[:strings.IndexByte(name, '"')])
				}
			}
			if want := []string{"catalog_multi_bags", "catalog_multi_labels", "catalog_multi_tags"}; !slices.Equal(tables, want) {
				t.Fatalf("junction tables created in order %q, want %q", tables, want)
			}
		}
	})
	t.Run("naming collision", func(t *testing.T) {
		sess := &catalogSession{d: sqlgen.SQLite, tables: map[string][]string{"catalog_notes": {"id", "tls_mode"}}}
		err := AutoMigrate[catalogNoteNative](ctx, sess)
		if err == nil || !strings.Contains(err.Error(), `the table has "tls_mode"`) {
			t.Fatalf("AutoMigrate = %v, want a naming collision", err)
		}
		if len(sess.execs) != 0 {
			t.Errorf("statements run before the collision error: %q", sess.execs)
		}
	})
}
