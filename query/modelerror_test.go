package query

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/internal/capture"
	"liteorm.org/internal/sqlgen"
)

// misshaped has an orm tag whose first token is an option, not a column name.
type misshaped struct {
	ID   int64 `orm:"pk,autoincrement"`
	Name string
}

// TestEntryPointsRejectMisshapedModel: every entry point that builds SQL over a
// model reports its tag error before building or running anything.
func TestEntryPointsRejectMisshapedModel(t *testing.T) {
	ctx := context.Background()
	sess := mockSession{d: sqlgen.SQLite}
	isTagErr := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "the first orm tag token is the column name")
	}
	if _, _, err := FromSubquery[misshaped](sess, "s", Select[tuser](sess)).buildSQL(); !isTagErr(err) {
		t.Errorf("FromSubquery: %v", err)
	}
	ins := sqlgen.Insert{Table: "misshaped", Columns: []string{"name"}, Rows: [][]any{{"x"}}}
	if err := capture.InsertValue(ctx, sess, ins, reflect.ValueOf(&misshaped{}).Elem()); !isTagErr(err) {
		t.Errorf("capture.Insert: %v", err)
	}
	if err := captureMany(ctx, sess, ins, []*misshaped{{}}); !isTagErr(err) {
		t.Errorf("capture.InsertMany: %v", err)
	}
	if _, _, err := Select[misshaped](sess).buildSQL(); !isTagErr(err) {
		t.Errorf("Select: %v", err)
	}
}

type unknownOption struct {
	ID   int64
	Name string `orm:"name,dflt:x"`
}

type omitsNothing struct {
	ID   int64
	Name string `orm:"name,omitzero"`
}

type twoTitles struct {
	ID    int64
	Name  string `orm:"name"`
	Title string `orm:"Name"`
}

// checkRefused checks that every call that takes the model T returns an error with want and
// sends nothing.
func checkRefused[T any](t *testing.T, want string) {
	t.Helper()
	ctx := context.Background()
	id := Col[int64]("id")
	f := &fakeSession{d: sqlgen.Postgres, affected: 1}
	r := NewRepo[T](f)
	for call, run := range map[string]func() error{
		"Select":       func() error { _, err := Select[T](f).All(ctx); return err },
		"Count":        func() error { _, err := Select[T](f).Count(ctx); return err },
		"Pluck":        func() error { _, err := Pluck(ctx, Select[T](f), id); return err },
		"FromSubquery": func() error { _, err := FromSubquery[T](f, "s", Select[tuser](f)).All(ctx); return err },
		"Get":          func() error { _, err := r.Get(ctx, 1); return err },
		"Find":         func() error { _, err := r.Find(ctx, id.Eq(1)); return err },
		"Insert":       func() error { return r.Insert(ctx, new(T)) },
		"InsertMany":   func() error { return r.InsertMany(ctx, make([]T, 2)) },
		"Upsert":       func() error { return r.Upsert(ctx, new(T), OnConflict("name")) },
		"UpsertMany":   func() error { return r.UpsertMany(ctx, make([]T, 2), OnConflict("name")) },
		"IfAbsent":     func() error { _, err := r.InsertIfAbsent(ctx, new(T), "name"); return err },
		"Repo.Update":  func() error { return r.Update(ctx, new(T)) },
		"Repo.Delete":  func() error { return r.Delete(ctx, 1) },
		"Update":       func() error { _, err := Update[T](f).Set(id.To(1)).Filter(id.Eq(2)).Exec(ctx); return err },
		"Delete":       func() error { _, err := Delete[T](f).Filter(id.Eq(2)).Exec(ctx); return err },
		"InsertFrom": func() error {
			_, err := InsertFrom[T](f, Select[tuser](f)).Set(Col[string]("name").ToExpr("?", id)).Exec(ctx)
			return err
		},
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v; want an error with %q", call, err, want)
		}
	}
	if len(f.queries) != 0 {
		t.Errorf("ran %q", f.queries)
	}
}

// TestEntryPointsRejectWrongOption: a wrong option in a tag, or one column for two fields,
// is an error of every read and write of the model, before anything is sent.
func TestEntryPointsRejectWrongOption(t *testing.T) {
	checkRefused[unknownOption](t, `liteorm: model unknownOption: field Name: unknown orm tag option "dflt"`)
	checkRefused[omitsNothing](t, `liteorm: model omitsNothing: field Name: omitzero needs a default:`)
	checkRefused[twoTitles](t, `liteorm: model twoTitles: fields Name and Title both map to column "Name"; give one a distinct column name`)
}

// TestResultTypeWithWrongOption: a struct that only takes a result has no use for the
// options, and may embed two models, so neither is an error.
func TestResultTypeWithWrongOption(t *testing.T) {
	ctx := context.Background()
	id := Col[int64]("id")
	f := &fakeSession{d: sqlgen.Postgres, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"id", "name"}, data: [][]any{{int64(1), "a"}}}
	}}
	if got, err := Raw[unknownOption](ctx, f, "SELECT id, name FROM t"); err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Errorf("Raw: %v, %v", got, err)
	}
	if got, err := Into[tuser, omitsNothing](ctx, Select[tuser](f), id.Expr(), Col[string]("name").Expr()); err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Errorf("Into: %v, %v", got, err)
	}
	if got, err := Raw[struct {
		tuser
		unknownOption
	}](ctx, f, "SELECT id, name FROM t"); err != nil || len(got) != 1 {
		t.Errorf("Raw into two embeds: %v, %v", got, err)
	}
}
