package orm

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
	"liteorm.org/query"
)

type dtTicket struct {
	Code string       `orm:"code,pk,type:varchar(10)"`
	At   time.Time    `orm:"at,type:datetime"`
	Upd  time.Time    `orm:"upd,type:datetime,autoupdatetime"`
	Gone sql.NullTime `orm:"gone,type:datetime,soft_delete"`
}

// TestWritesMarkDeclaredTypes: every value an orm write or key lookup binds to a
// column whose field declares its type is marked with it on a dialect that binds
// by it, and none is elsewhere.
func TestWritesMarkDeclaredTypes(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	row := func() *dtTicket { return &dtTicket{Code: "a", At: at, Gone: sql.NullTime{Time: at, Valid: true}} }
	for name, do := range map[string]func(r *Repo[dtTicket]) error{
		"Create":          func(r *Repo[dtTicket]) error { return r.Create(ctx, row()) },
		"CreateInBatches": func(r *Repo[dtTicket]) error { return r.CreateInBatches(ctx, []*dtTicket{row()}, 0) },
		"Upsert":          func(r *Repo[dtTicket]) error { return r.Upsert(ctx, row(), query.OnConflict("code")) },
		"Update":          func(r *Repo[dtTicket]) error { return r.Update(ctx, row()) },
		"Delete":          func(r *Repo[dtTicket]) error { return r.Delete(ctx, row()) },
		"ForceDelete":     func(r *Repo[dtTicket]) error { return r.ForceDelete(ctx, row()) },
		"Get":             func(r *Repo[dtTicket]) error { _, _ = r.Get(ctx, "a"); return nil },
		"GetByKeys":       func(r *Repo[dtTicket]) error { _, err := r.GetByKeys(ctx, "a", "b"); return err },
		"Save's probe":    func(r *Repo[dtTicket]) error { _ = r.Save(ctx, row()); return nil },
	} {
		s := &recordSession{d: sqlgen.MSSQL}
		if err := do(NewRepo[dtTicket](s)); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(s.args[0]) == 0 {
			t.Errorf("%s binds nothing: %s", name, s.stmts[0])
		}
		for i, a := range s.args[0] {
			if _, ok := a.(typedarg.Arg); !ok {
				t.Errorf("%s: argument %d of %s is %#v, want it marked", name, i+1, s.stmts[0], a)
			}
		}
		s = &recordSession{d: sqlgen.Postgres}
		if err := do(NewRepo[dtTicket](s)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, a := range s.args[0] {
			if _, ok := a.(typedarg.Arg); ok {
				t.Errorf("%s: Postgres gets the marked argument %#v", name, a)
			}
		}
	}
}
