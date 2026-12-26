package orm

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/query"
)

type roleDoc struct {
	Key  time.Time    `orm:"key,pk"`
	At   time.Time    `orm:"at"`
	Upd  time.Time    `orm:"upd,autoupdatetime"`
	Gone sql.NullTime `orm:"gone,soft_delete"`
}

func (roleDoc) TableName() string { return "role_docs" }

// oneDoc answers a query with one row whose columns are all at.
type oneDoc struct {
	noRows
	at   time.Time
	read bool
}

func (r *oneDoc) Next() bool                 { first := !r.read; r.read = true; return first }
func (r *oneDoc) Columns() ([]string, error) { return []string{"key", "at"}, nil }
func (r *oneDoc) Scan(dest ...any) error {
	for _, d := range dest {
		if s, ok := d.(sql.Scanner); ok {
			if err := s.Scan(r.at); err != nil {
				return err
			}
			continue
		}
		*d.(*time.Time) = r.at
	}
	return nil
}

type docSession struct {
	recordSession
	at time.Time
}

func (s *docSession) QueryContext(ctx context.Context, q string, args ...any) (liteorm.Rows, error) {
	_, _ = s.recordSession.QueryContext(ctx, q, args...)
	return &oneDoc{at: s.at}, nil
}

// TestArgumentRoles: on a dialect whose backend binds by it, each time an orm verb
// binds carries the role of its place. The roles of a statement are spelled one
// letter an argument: w for written, c for compared.
func TestArgumentRoles(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	null := sql.NullTime{Time: at, Valid: true}
	doc := func() *roleDoc { return &roleDoc{Key: at, At: at, Upd: at, Gone: null} }
	col := query.Col[time.Time]("at")
	for name, c := range map[string]struct {
		run  func(r *Repo[roleDoc]) error
		want string // of the last statement
	}{
		"Create":          {func(r *Repo[roleDoc]) error { return r.Create(ctx, doc()) }, "wwww"},
		"CreateInBatches": {func(r *Repo[roleDoc]) error { return r.CreateInBatches(ctx, []*roleDoc{doc(), doc()}, 0) }, "wwwwwwww"},
		"Upsert":          {func(r *Repo[roleDoc]) error { return r.Upsert(ctx, doc(), query.OnConflict("key")) }, "cwwww"},
		"Update":          {func(r *Repo[roleDoc]) error { return r.Update(ctx, doc()) }, "wwwc"},
		"optimistic lock": {func(r *Repo[roleDoc]) error {
			_, err := query.Update[roleDoc](r.core.sess).Set(col.To(at)).Filter(col.Eq(at)).Exec(ctx)
			return err
		}, "wc"},
		"Updates":       {func(r *Repo[roleDoc]) error { return r.Updates(ctx, doc(), "at") }, "wc"},
		"FirstOrCreate": {func(r *Repo[roleDoc]) error { _, err := r.FirstOrCreate(ctx, doc(), col.Eq(at)); return err }, "c"},
		"soft delete":   {func(r *Repo[roleDoc]) error { return r.Delete(ctx, doc()) }, "wwc"},
		"ForceDelete":   {func(r *Repo[roleDoc]) error { return r.ForceDelete(ctx, doc()) }, "c"},
		"Get":           {func(r *Repo[roleDoc]) error { _, err := r.Get(ctx, at); return err }, "c"},
		"GetByKeys":     {func(r *Repo[roleDoc]) error { _, err := r.GetByKeys(ctx, at, at); return err }, "cc"},
		"scoped Find":   {func(r *Repo[roleDoc]) error { _, err := r.Where("at < ?", at).Filter(col.In(at)).Find(ctx); return err }, "cc"},
		"FindInBatches": {func(r *Repo[roleDoc]) error {
			batches := 0
			return r.Where("at < ?", at).FindInBatches(ctx, 1, func([]roleDoc) error {
				if batches++; batches == 2 {
					return context.Canceled
				}
				return nil
			})
		}, "cc"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &docSession{recordSession: recordSession{d: sqlgen.MSSQL}, at: at}
			if err := c.run(NewRepo[roleDoc](s)); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			last := len(s.stmts) - 1
			got := ""
			for i, a := range s.args[last] {
				m, _ := a.(typedarg.Arg)
				switch m.Role {
				case typedarg.Written:
					got += "w"
				case typedarg.Compared:
					got += "c"
				default:
					t.Errorf("argument %d is %#v, with no role", i+1, a)
				}
			}
			if got != c.want {
				t.Errorf("%s binds %q, want %q", s.stmts[last], got, c.want)
			}
		})
	}
}
