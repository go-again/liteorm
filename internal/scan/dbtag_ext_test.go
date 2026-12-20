package scan_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type uniqTagged struct {
	ID   int64
	Name string `db:"name,uniq"`
}

// TestUnknownDBTagOptionIsAModelError: both front-ends reject the model, with
// an error naming the model, the field and the option, and nothing runs.
func TestUnknownDBTagOptionIsAModelError(t *testing.T) {
	const want = `model uniqTagged: field Name: unknown db tag option "uniq"`
	_, err := orm.SchemaOf[uniqTagged]()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("orm.SchemaOf: %v, want an error containing %q", err, want)
	}
	sess := &noSession{}
	_, err = query.Select[uniqTagged](sess).All(context.Background())
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("query.Select: %v, want an error containing %q", err, want)
	}
	err = query.NewRepo[uniqTagged](sess).Insert(context.Background(), &uniqTagged{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("query.Repo.Insert: %v, want an error containing %q", err, want)
	}
	if sess.calls != 0 {
		t.Errorf("%d statements ran for an invalid model", sess.calls)
	}
}

// noSession counts the statements it is handed and fails each one.
type noSession struct{ calls int }

func (s *noSession) QueryContext(context.Context, string, ...any) (liteorm.Rows, error) {
	s.calls++
	return nil, errors.New("noSession: no database")
}

func (s *noSession) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	s.calls++
	return nil, errors.New("noSession: no database")
}

func (s *noSession) Dialect() dialect.Dialect { return sqlgen.SQLite }
func (s *noSession) Logger() *slog.Logger     { return slog.Default() }
