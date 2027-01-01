package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

var (
	errServer = errors.New("refused by the server")
	errMapped = errors.New("normalized")
)

// failServer opens connections on which every statement starting with refuse
// fails with errServer, and every query fails after its first row.
type failServer struct{ refuse string }

func (s *failServer) Connect(context.Context) (driver.Conn, error) { return failConn{s}, nil }
func (*failServer) Driver() driver.Driver                          { return nil }

type failConn struct{ s *failServer }

func (failConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no statements") }
func (failConn) Close() error                        { return nil }
func (c failConn) Begin() (driver.Tx, error)         { return c, nil }
func (failConn) Commit() error                       { return nil }
func (failConn) Rollback() error                     { return nil }

func (c failConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if c.s.refuse != "" && strings.HasPrefix(query, c.s.refuse) {
		return nil, errServer
	}
	return driver.RowsAffected(0), nil
}

func (failConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &failRows{}, nil
}

type failRows struct{ read bool }

func (*failRows) Columns() []string { return []string{"n"} }
func (*failRows) Close() error      { return nil }
func (r *failRows) Next(dest []driver.Value) error {
	if r.read {
		return errServer
	}
	r.read = true
	dest[0] = int64(1)
	return nil
}

func newFailPool(t *testing.T, s *failServer) *Pool {
	t.Helper()
	db := sql.OpenDB(s)
	t.Cleanup(func() { _ = db.Close() })
	return NewPool(db, Config{Dialect: sqlgen.MySQL, Normalize: func(err error) error {
		if errors.Is(err, errServer) {
			return fmt.Errorf("%w: %w", errMapped, err)
		}
		return err
	}})
}

// TestRowsErrIsNormalized: an error that ends the rows is normalized as the
// error of a statement is.
func TestRowsErrIsNormalized(t *testing.T) {
	rows, err := newFailPool(t, &failServer{}).Query(t.Context(), "SELECT n")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); n != 1 || !errors.Is(err, errMapped) || !errors.Is(err, errServer) {
		t.Errorf("after %d rows Err = %v, want the normalized driver error after 1", n, err)
	}
}

// TestFailedSavepointStatements: a savepoint the server refuses to set is not
// begun, and one it refuses to release or roll back to stays open, so it can be
// ended again. Each error is normalized, and the transaction goes on.
func TestFailedSavepointStatements(t *testing.T) {
	ctx := t.Context()
	s := &failServer{refuse: "SAVEPOINT"}
	tx, err := newFailPool(t, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sp, err := tx.Begin(ctx); sp != nil || !errors.Is(err, errMapped) {
		t.Fatalf("a refused SAVEPOINT: Begin = %v, %v, want the normalized error", sp, err)
	}

	for _, c := range []struct {
		refuse string
		commit bool
	}{{"RELEASE", true}, {"RELEASE", false}, {"ROLLBACK TO", false}} {
		s.refuse = ""
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		end := sp.Rollback
		if c.commit {
			end = sp.Commit
		}
		s.refuse = c.refuse
		if err := end(ctx); !errors.Is(err, errMapped) {
			t.Errorf("a refused %s (commit %v) = %v, want the normalized error", c.refuse, c.commit, err)
		}
		if _, err := sp.Exec(ctx, "INSERT"); err != nil {
			t.Errorf("a statement after a refused %s: %v, want the savepoint still open", c.refuse, err)
		}
		s.refuse = ""
		if err := end(ctx); err != nil {
			t.Errorf("ending again after a refused %s: %v", c.refuse, err)
		}
		if err := end(ctx); !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("ending an ended savepoint = %v, want sql.ErrTxDone", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("the transaction after the refused savepoint statements: %v", err)
	}
}

// TestFailedNamesTheContext: a statement that finds its connection closed because ctx ended
// reports the error of ctx, also on a pinned connection, which is gone then.
func TestFailedNamesTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := runner{norm: func(err error) error { return err }}
	for _, lost := range []error{driver.ErrBadConn, sql.ErrConnDone} {
		if err := r.failed(ctx, lost); err != lost {
			t.Errorf("before the context ends: %v, want %v", err, lost)
		}
	}
	cancel()
	for _, lost := range []error{driver.ErrBadConn, sql.ErrConnDone} {
		if err := r.failed(ctx, lost); !errors.Is(err, context.Canceled) || !errors.Is(err, lost) {
			t.Errorf("after it: %v, want the error of the context and %v", err, lost)
		}
	}
}
