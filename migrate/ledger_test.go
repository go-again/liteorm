package migrate

import (
	"context"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// recQuerier is a Querier + Beginner that records every statement and reports
// the ledger table as present but empty.
type recQuerier struct{ stmts []string }

func (q *recQuerier) QueryContext(_ context.Context, query string, _ ...any) (liteorm.Rows, error) {
	q.stmts = append(q.stmts, query)
	if strings.Contains(query, "information_schema") || strings.Contains(query, "pg_") {
		return &rowsOf{n: 1}, nil // the ledger table has columns
	}
	return &rowsOf{}, nil // … but no row
}

func (q *recQuerier) ExecContext(_ context.Context, query string, _ ...any) (liteorm.Result, error) {
	q.stmts = append(q.stmts, query)
	return affected(1), nil
}

func (q *recQuerier) Begin(ctx context.Context) (liteorm.Tx, error) {
	return q.BeginTx(ctx, liteorm.TxOptions{})
}

func (q *recQuerier) BeginTx(context.Context, liteorm.TxOptions) (liteorm.Tx, error) {
	q.stmts = append(q.stmts, "BEGIN")
	return recTx{q}, nil
}

type recTx struct{ *recQuerier }

func (t recTx) Begin(context.Context) (liteorm.Tx, error) { return t, nil }
func (t recTx) Commit(context.Context) error {
	t.stmts = append(t.stmts, "COMMIT")
	return nil
}
func (t recTx) Rollback(context.Context) error {
	t.stmts = append(t.stmts, "ROLLBACK")
	return nil
}

type rowsOf struct{ n int }

func (r *rowsOf) Next() bool                 { r.n--; return r.n >= 0 }
func (r *rowsOf) Scan(...any) error          { return nil }
func (r *rowsOf) Columns() ([]string, error) { return nil, nil }
func (r *rowsOf) Close() error               { return nil }
func (r *rowsOf) Err() error                 { return nil }
func (r *rowsOf) Values() ([]any, error)     { return nil, nil }

type affected int64

func (a affected) RowsAffected() int64 { return int64(a) }

// TestReseedLocksLedgerFirst: on a row-locking dialect, seeding an existing but
// empty ledger takes the table lock inside the transaction before the guarded
// insert, so concurrent runners can't both insert a row.
func TestReseedLocksLedgerFirst(t *testing.T) {
	q := &recQuerier{}
	m := New(liteorm.New(q, sqlgen.Postgres))
	if err := m.ensureLedger(context.Background()); err != nil {
		t.Fatal(err)
	}
	begin, lock, insert := -1, -1, -1
	for i, s := range q.stmts {
		switch {
		case s == "BEGIN":
			begin = i
		case strings.HasPrefix(s, "LOCK TABLE"):
			lock = i
		case strings.HasPrefix(s, "INSERT INTO"):
			insert = i
		}
	}
	if begin < 0 || lock != begin+1 || insert != lock+1 {
		t.Fatalf("statements = %q; want BEGIN, LOCK TABLE, INSERT in that order", q.stmts)
	}
	for _, s := range q.stmts {
		if strings.HasPrefix(s, "CREATE TABLE") {
			t.Fatalf("an existing ledger table must not be re-created: %q", q.stmts)
		}
	}
}
