package orm

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// recordSession records every statement it is handed. Exec reports one affected
// row; Query returns no rows.
type recordSession struct {
	d     dialect.Dialect
	stmts []string
	args  [][]any
}

func (s *recordSession) QueryContext(_ context.Context, q string, args ...any) (liteorm.Rows, error) {
	s.stmts = append(s.stmts, q)
	s.args = append(s.args, args)
	return noRows{}, nil
}

func (s *recordSession) ExecContext(_ context.Context, q string, args ...any) (liteorm.Result, error) {
	s.stmts = append(s.stmts, q)
	s.args = append(s.args, args)
	return oneRow{}, nil
}

func (s *recordSession) Dialect() dialect.Dialect { return s.d }
func (s *recordSession) Logger() *slog.Logger     { return slog.Default() }

type oneRow struct{}

func (oneRow) RowsAffected() int64 { return 1 }

type noRows struct{}

func (noRows) Next() bool                 { return false }
func (noRows) Scan(...any) error          { return fmt.Errorf("noRows: no row") }
func (noRows) Columns() ([]string, error) { return nil, nil }
func (noRows) Close() error               { return nil }
func (noRows) Err() error                 { return nil }
func (noRows) Values() ([]any, error)     { return nil, nil }

// wrPost has a read-only column and a hook that records the columns it is told
// the write touches.
type wrPost struct {
	ID    int64
	Slug  string `orm:"slug,unique"`
	Title string
	Body  string
	Views int `orm:"views,readonly"`
}

func (wrPost) TableName() string { return "wr_posts" }

var wrPostHookCols []string

func (p *wrPost) BeforeCreate(_ context.Context, ev *Event[wrPost]) error {
	wrPostHookCols = slices.Clone(ev.Columns)
	return nil
}

var (
	insertColsRe = regexp.MustCompile(`INSERT INTO "[a-z_]+" \(([^)]*)\)`)
	updateSetRe  = regexp.MustCompile(`DO UPDATE SET (.*?)(?: RETURNING|$)`)
)

// quotedNames returns the double-quoted identifiers in s, in order.
func quotedNames(s string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// upsertColumns returns the inserted and updated columns of the recorded upsert.
func upsertColumns(t *testing.T, q string) (inserted, updated []string) {
	t.Helper()
	ins := insertColsRe.FindStringSubmatch(q)
	if ins == nil {
		t.Fatalf("no INSERT column list in %q", q)
	}
	inserted = quotedNames(ins[1])
	if up := updateSetRe.FindStringSubmatch(q); up != nil {
		for _, n := range quotedNames(up[1]) {
			if !slices.Contains(updated, n) {
				updated = append(updated, n)
			}
		}
	}
	return inserted, updated
}

func TestUpsertWritesTheRepoColumnSet(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		repo         func(*Repo[wrPost]) *Repo[wrPost]
		wantInserted []string
		wantUpdated  []string
	}{
		{"readonly", func(r *Repo[wrPost]) *Repo[wrPost] { return r },
			[]string{"slug", "title", "body"}, []string{"title", "body"}},
		{"Omit", func(r *Repo[wrPost]) *Repo[wrPost] { return r.Omit("Body") },
			[]string{"slug", "title"}, []string{"title"}},
		{"Select", func(r *Repo[wrPost]) *Repo[wrPost] { return r.Select("slug", "body") },
			[]string{"slug", "body"}, []string{"body"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			wrPostHookCols = nil
			p := &wrPost{Slug: "s", Title: "t", Body: "b", Views: 9}
			if err := c.repo(NewRepo[wrPost](rec)).Upsert(ctx, p, query.OnConflict("slug")); err != nil {
				t.Fatal(err)
			}
			if len(rec.stmts) != 1 {
				t.Fatalf("statements = %q, want one upsert", rec.stmts)
			}
			inserted, updated := upsertColumns(t, rec.stmts[0])
			if !slices.Equal(inserted, c.wantInserted) {
				t.Errorf("inserted columns = %v, want %v\n%s", inserted, c.wantInserted, rec.stmts[0])
			}
			if !slices.Equal(updated, c.wantUpdated) {
				t.Errorf("updated columns = %v, want %v\n%s", updated, c.wantUpdated, rec.stmts[0])
			}
			if !slices.Equal(wrPostHookCols, inserted) {
				t.Errorf("hook saw columns %v, statement inserts %v", wrPostHookCols, inserted)
			}
		})
	}
}

func TestUpsertExplicitUpdateOutsideWriteSet(t *testing.T) {
	rec := &recordSession{d: sqlgen.SQLite}
	p := &wrPost{Slug: "s"}
	err := NewRepo[wrPost](rec).Omit("body").Upsert(context.Background(), p, query.OnConflict("slug").DoUpdate("body"))
	if err == nil || !strings.Contains(err.Error(), "body") {
		t.Fatalf("err = %v, want an error naming the omitted update column", err)
	}
	if len(rec.stmts) != 0 {
		t.Errorf("statements ran: %q", rec.stmts)
	}
}

// wrWide has ten caller-assigned columns.
type wrWide struct {
	ID                         int64 `orm:"id,pk,noauto"`
	A, B, C, D, E, F, G, H, I2 string
}

func (wrWide) TableName() string { return "wr_wides" }

func TestCreateInBatchesStaysUnderBindLimit(t *testing.T) {
	for _, size := range []int{0, 1000} {
		t.Run(fmt.Sprint("size=", size), func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			vs := make([]*wrWide, 1000)
			for i := range vs {
				vs[i] = &wrWide{ID: int64(i + 1)}
			}
			if err := NewRepo[wrWide](rec).CreateInBatches(context.Background(), vs, size); err != nil {
				t.Fatal(err)
			}
			total := 0
			for i, args := range rec.args {
				if len(args) > 900 {
					t.Errorf("statement %d binds %d values, want at most 900", i, len(args))
				}
				total += len(args)
			}
			if total != 1000*10 {
				t.Errorf("bound %d values over %d statements, want %d", total, len(rec.stmts), 1000*10)
			}
		})
	}
}

// wrNoKey has no primary key.
type wrNoKey struct {
	Name string
}

func (wrNoKey) TableName() string { return "wr_no_keys" }

type wrSoft struct {
	ID        int64
	Name      string
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

func (wrSoft) TableName() string { return "wr_softs" }

func verbsOnNil[T any]() map[string]func(context.Context, *Repo[T]) error {
	return map[string]func(context.Context, *Repo[T]) error{
		"Create":      func(ctx context.Context, r *Repo[T]) error { return r.Create(ctx, nil) },
		"Update":      func(ctx context.Context, r *Repo[T]) error { return r.Update(ctx, nil) },
		"Updates":     func(ctx context.Context, r *Repo[T]) error { return r.Updates(ctx, nil, "name") },
		"Delete":      func(ctx context.Context, r *Repo[T]) error { return r.Delete(ctx, nil) },
		"ForceDelete": func(ctx context.Context, r *Repo[T]) error { return r.ForceDelete(ctx, nil) },
		"Restore":     func(ctx context.Context, r *Repo[T]) error { return r.Restore(ctx, nil) },
		"Save":        func(ctx context.Context, r *Repo[T]) error { return r.Save(ctx, nil) },
		"Upsert": func(ctx context.Context, r *Repo[T]) error {
			return r.Upsert(ctx, nil, query.OnConflict("name"))
		},
	}
}

func checkNilVerbs[T any](t *testing.T) {
	for name, verb := range verbsOnNil[T]() {
		t.Run(name, func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			var err error
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("panicked: %v", p)
					}
				}()
				err = verb(context.Background(), NewRepo[T](rec))
			}()
			if err == nil {
				t.Fatal("err = nil, want an error for a nil model")
			}
			if len(rec.stmts) != 0 {
				t.Errorf("statements ran: %q", rec.stmts)
			}
		})
	}
}

func TestWriteVerbsRejectNilModel(t *testing.T) {
	t.Run("withKey", checkNilVerbs[wrSoft])
	t.Run("withoutKey", checkNilVerbs[wrNoKey])
}

func TestUnknownWriteNamesAreErrors(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(*Repo[wrPost], *wrPost) error{
		"Select.Create": func(r *Repo[wrPost], p *wrPost) error { return r.Select("Titel").Create(ctx, p) },
		"Select.Update": func(r *Repo[wrPost], p *wrPost) error { return r.Select("Titel").Update(ctx, p) },
		"Omit.Create":   func(r *Repo[wrPost], p *wrPost) error { return r.Omit("Titel").Create(ctx, p) },
		"Omit.Update":   func(r *Repo[wrPost], p *wrPost) error { return r.Omit("Titel").Update(ctx, p) },
		"Updates":       func(r *Repo[wrPost], p *wrPost) error { return r.Updates(ctx, p, "title", "Titel") },
		"Select.Save":   func(r *Repo[wrPost], p *wrPost) error { return r.Select("Titel").Save(ctx, p) },
		"Omit.Upsert": func(r *Repo[wrPost], p *wrPost) error {
			return r.Omit("Titel").Upsert(ctx, p, query.OnConflict("slug"))
		},
		"Select.CreateInBatches": func(r *Repo[wrPost], p *wrPost) error {
			return r.Select("Titel").CreateInBatches(ctx, []*wrPost{p}, 10)
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			err := run(NewRepo[wrPost](rec), &wrPost{ID: 1, Slug: "s"})
			if err == nil || !strings.Contains(err.Error(), `"Titel"`) {
				t.Fatalf("err = %v, want an error naming \"Titel\"", err)
			}
			if len(rec.stmts) != 0 {
				t.Errorf("statements ran: %q", rec.stmts)
			}
		})
	}
	t.Run("knownNamesPass", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		if err := NewRepo[wrPost](rec).Select("Title", "body").Omit("views").Update(ctx, &wrPost{ID: 1}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestKeyLookupsIgnorePaging(t *testing.T) {
	ctx := context.Background()
	repo := NewRepo[wrPost](nil)
	paged := func(rec *recordSession) *Repo[wrPost] {
		r := *repo
		r.core.sess = rec
		return r.Where("title <> ?", "x").Offset(5).Limit(1).OrderBy(query.Desc(query.Col[string]("title")))
	}
	t.Run("Get", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		_, _ = paged(rec).Get(ctx, 1)
		assertUnpaged(t, rec, true)
	})
	t.Run("GetByKeys", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		_, _ = paged(rec).GetByKeys(ctx, 1, 2)
		assertUnpaged(t, rec, false)
	})
	t.Run("FirstOrInitKeepsOrder", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		_, _ = paged(rec).FirstOrInit(ctx, &wrPost{})
		if len(rec.stmts) != 1 {
			t.Fatalf("statements = %q", rec.stmts)
		}
		q := rec.stmts[0]
		if !strings.Contains(q, "ORDER BY \"title\" DESC") || strings.Contains(q, "OFFSET") {
			t.Errorf("FirstOrInit lookup = %q, want the view's order and no offset", q)
		}
	})
}

func assertUnpaged(t *testing.T, rec *recordSession, wantLimitOne bool) {
	t.Helper()
	if len(rec.stmts) != 1 {
		t.Fatalf("statements = %q", rec.stmts)
	}
	q := rec.stmts[0]
	if !strings.Contains(q, `title <> ?`) {
		t.Errorf("lookup %q dropped the view's Where", q)
	}
	if strings.Contains(q, "ORDER BY") || strings.Contains(q, "OFFSET") {
		t.Errorf("lookup %q carries the view's order or offset", q)
	}
	if strings.Contains(q, "LIMIT") != wantLimitOne || (wantLimitOne && !strings.Contains(q, "LIMIT 1")) {
		t.Errorf("lookup %q: want LIMIT 1 = %v", q, wantLimitOne)
	}
}

type selKeyDoc struct {
	Code  string `orm:"code,pk,noauto"`
	Title string
	Body  string
}

func (selKeyDoc) TableName() string { return "sel_key_docs" }

type selKeyPair struct {
	A     int64 `orm:"a,pk"`
	B     int64 `orm:"b,pk"`
	Title string
	Body  string
}

func (selKeyPair) TableName() string { return "sel_key_pairs" }

// A Select scope narrows the written value columns; an insert still writes the
// caller-assigned key columns, which identify the row.
func TestSelectCreateKeepsAssignedKey(t *testing.T) {
	ctx := context.Background()
	t.Run("noauto", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		r := NewRepo[selKeyDoc](rec).Select("title")
		if err := r.Create(ctx, &selKeyDoc{Code: "k1", Title: "t", Body: "b"}); err != nil {
			t.Fatal(err)
		}
		if err := r.CreateInBatches(ctx, []*selKeyDoc{{Code: "k2", Title: "t"}}, 10); err != nil {
			t.Fatal(err)
		}
		for _, q := range rec.stmts {
			got, _ := upsertColumns(t, q)
			if want := []string{"code", "title"}; !slices.Equal(got, want) {
				t.Errorf("inserted columns = %v, want %v\n%s", got, want, q)
			}
		}
	})
	t.Run("composite", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		if err := NewRepo[selKeyPair](rec).Select("Body").Create(ctx, &selKeyPair{A: 1, B: 2, Body: "b"}); err != nil {
			t.Fatal(err)
		}
		got, _ := upsertColumns(t, rec.stmts[0])
		if want := []string{"a", "b", "body"}; !slices.Equal(got, want) {
			t.Errorf("inserted columns = %v, want %v\n%s", got, want, rec.stmts[0])
		}
	})
	t.Run("update unchanged", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		if err := NewRepo[selKeyDoc](rec).Select("title").Update(ctx, &selKeyDoc{Code: "k1", Title: "t"}); err != nil {
			t.Fatal(err)
		}
		if q := rec.stmts[0]; !strings.Contains(q, `SET "title" = ?`) || strings.Contains(q, `SET "code"`) {
			t.Errorf("update = %q, want only title set", q)
		}
	})
}

// wrStamped is a soft-delete model with an autoupdatetime column whose update
// hooks record the columns they are told the write touches.
type wrStamped struct {
	ID        int64
	Name      string
	UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (wrStamped) TableName() string { return "wr_stampeds" }

var wrStampedHookCols [][]string

func (*wrStamped) BeforeUpdate(_ context.Context, ev *Event[wrStamped]) error {
	wrStampedHookCols = append(wrStampedHookCols, slices.Clone(ev.Columns))
	return nil
}

func (*wrStamped) AfterUpdate(_ context.Context, ev *Event[wrStamped]) error {
	wrStampedHookCols = append(wrStampedHookCols, slices.Clone(ev.Columns))
	return nil
}

// Restore is an UPDATE, so it stamps an autoupdatetime column and writes it in
// the same statement that clears the soft-delete column; the update hooks see
// both columns.
func TestRestoreStampsAutoUpdateTime(t *testing.T) {
	wrStampedHookCols = nil
	rec := &recordSession{d: sqlgen.SQLite}
	v := &wrStamped{ID: 7, Name: "x", DeletedAt: sql.NullTime{Time: time.Unix(1, 0), Valid: true}}
	before := time.Now().UTC().Add(-time.Second)
	if err := NewRepo[wrStamped](rec).Restore(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if len(rec.stmts) != 1 {
		t.Fatalf("statements = %q, want one UPDATE", rec.stmts)
	}
	q, args := rec.stmts[0], rec.args[0]
	set, _, _ := strings.Cut(strings.TrimPrefix(q, `UPDATE "wr_stampeds" SET `), " WHERE ")
	if got, want := quotedNames(set), []string{"deleted_at", "updated_at"}; !slices.Equal(got, want) {
		t.Errorf("SET columns = %v, want %v (in %q)", got, want, q)
	}
	if len(args) != 3 || args[0] != nil {
		t.Fatalf("args = %v, want [nil, <updated_at>, <id>]", args)
	}
	if ts, ok := args[1].(time.Time); !ok || ts.Before(before) {
		t.Errorf("updated_at arg = %v, want the current time", args[1])
	}
	if v.UpdatedAt.Before(before) {
		t.Errorf("in-memory UpdatedAt = %v, want the current time", v.UpdatedAt)
	}
	if v.DeletedAt.Valid {
		t.Errorf("in-memory DeletedAt = %v, want cleared", v.DeletedAt)
	}
	want := []string{"deleted_at", "updated_at"}
	if len(wrStampedHookCols) != 2 || !slices.Equal(wrStampedHookCols[0], want) || !slices.Equal(wrStampedHookCols[1], want) {
		t.Errorf("hook columns = %v, want %v before and after", wrStampedHookCols, want)
	}
}

// TestUpsertDoNothingWithUpdateColumns: a hand-built spec that both ignores the
// conflict and names update columns is an error before any hook or statement
// runs.
func TestUpsertDoNothingWithUpdateColumns(t *testing.T) {
	rec := &recordSession{d: sqlgen.SQLite}
	wrPostHookCols = nil
	p := &wrPost{Slug: "s"}
	oc := query.OnConflictSpec{Columns: []string{"slug"}, Update: []string{"title"}, Action: query.UpsertDoNothing}
	err := NewRepo[wrPost](rec).Upsert(context.Background(), p, oc)
	if err == nil || !strings.Contains(err.Error(), "DoNothing") {
		t.Fatalf("err = %v, want a DoNothing with update columns error", err)
	}
	if len(rec.stmts) != 0 || wrPostHookCols != nil {
		t.Errorf("ran statements %q, hook columns %v", rec.stmts, wrPostHookCols)
	}
}
