package orm

import (
	"context"
	"log/slog"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type benchDoc struct {
	ID        int64
	Title     string
	Body      string
	Views     int
	Score     *float64
	CreatedAt time.Time `orm:"created_at,autocreatetime"`
	UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
}

type benchHookDoc struct {
	ID    int64
	Title string
	Body  string
}

func (d *benchHookDoc) BeforeCreate(context.Context, *Event[benchHookDoc]) error { return nil }
func (d *benchHookDoc) AfterSave(context.Context, *Event[benchHookDoc]) error    { return nil }

type benchEmbeddedHookDoc struct {
	benchHookDoc
}

// keySession answers every insert with keys rows of generated keys, or with a last
// insert id on a dialect that returns no rows.
type keySession struct {
	d    dialect.Dialect
	keys int
}

func (s keySession) QueryContext(context.Context, string, ...any) (liteorm.Rows, error) {
	return &keyRows{n: s.keys}, nil
}

func (s keySession) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	return keyResult{}, nil
}
func (s keySession) Dialect() dialect.Dialect { return s.d }
func (s keySession) Logger() *slog.Logger     { return slog.Default() }

type keyResult struct{}

func (keyResult) RowsAffected() int64          { return 1 }
func (keyResult) LastInsertId() (int64, error) { return 7, nil }

type keyRows struct{ i, n int }

func (r *keyRows) Next() bool                 { r.i++; return r.i <= r.n }
func (r *keyRows) Columns() ([]string, error) { return []string{"id"}, nil }
func (r *keyRows) Close() error               { return nil }
func (r *keyRows) Err() error                 { return nil }
func (r *keyRows) Values() ([]any, error)     { return []any{int64(r.i)}, nil }
func (r *keyRows) Scan(dest ...any) error {
	*dest[0].(*int64) = int64(r.i)
	return nil
}

func benchCreate[T any](b *testing.B, d dialect.Dialect, v *T) {
	ctx, repo := context.Background(), NewRepo[T](keySession{d, 1})
	b.ReportAllocs()
	for b.Loop() {
		if err := repo.Create(ctx, v); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCreate is an insert of one row without the database: the checks, the
// hooks, encoding and rendering, and reading the generated key back.
func BenchmarkCreate(b *testing.B) {
	doc := &benchDoc{Title: "a title", Body: "some text", Views: 3, Score: new(1.5)}
	b.Run("returning", func(b *testing.B) { benchCreate(b, sqlgen.SQLite, doc) })
	b.Run("lastinsertid", func(b *testing.B) { benchCreate(b, sqlgen.MySQL, doc) })
	b.Run("hooks", func(b *testing.B) {
		benchCreate(b, sqlgen.SQLite, &benchHookDoc{Title: "a title", Body: "some text"})
	})
	b.Run("embeddedhooks", func(b *testing.B) {
		benchCreate(b, sqlgen.SQLite, &benchEmbeddedHookDoc{benchHookDoc{Title: "a title", Body: "some text"}})
	})
}

// BenchmarkCreateInBatches is BenchmarkCreate for 100 rows in one statement.
func BenchmarkCreateInBatches(b *testing.B) {
	docs := make([]*benchDoc, 100)
	for i := range docs {
		docs[i] = &benchDoc{Title: "a title", Body: "some text", Views: i}
	}
	for name, d := range map[string]dialect.Dialect{"returning": sqlgen.SQLite, "lastinsertid": sqlgen.MySQL} {
		b.Run(name, func(b *testing.B) {
			ctx, repo := context.Background(), NewRepo[benchDoc](keySession{d, len(docs)})
			b.ReportAllocs()
			for b.Loop() {
				if err := repo.CreateInBatches(ctx, docs, 0); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
