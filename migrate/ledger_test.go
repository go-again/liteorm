package migrate

import (
	"context"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// recQuerier is a Querier + Beginner that records every statement and reports
// the ledger table as present but empty.
type recQuerier struct{ stmts []string }

func (q *recQuerier) Query(_ context.Context, query string, _ ...any) (liteorm.Rows, error) {
	q.stmts = append(q.stmts, query)
	if strings.Contains(query, "information_schema") || strings.Contains(query, "pg_") {
		return &rowsOf{n: 1}, nil // the ledger table has columns
	}
	return &rowsOf{}, nil // … but no row
}

func (q *recQuerier) Exec(_ context.Context, query string, _ ...any) (liteorm.Result, error) {
	q.stmts = append(q.stmts, query)
	return affected(1), nil
}

func (q *recQuerier) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return q.BeginTx(ctx, liteorm.TxOptions{})
}

func (q *recQuerier) BeginTx(context.Context, liteorm.TxOptions) (liteorm.BackendTx, error) {
	q.stmts = append(q.stmts, "BEGIN")
	return recTx{q}, nil
}

type recTx struct{ *recQuerier }

func (t recTx) Begin(context.Context) (liteorm.BackendTx, error) { return t, nil }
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

// TestCheckStepBlockBodies: in a StatementBegin block, the transaction-control
// checks stop at the first CREATE TRIGGER / PROCEDURE / FUNCTION (whose body
// the splitter may misread), while the PRAGMA foreign_keys check covers the
// whole block.
func TestCheckStepBlockBodies(t *testing.T) {
	block := func(body string) string {
		return "-- +goose StatementBegin\n" + body + "\n-- +goose StatementEnd\n"
	}
	cases := []struct {
		name   string
		body   string
		refuse string // substring of the refusal, or "" to accept
	}{
		{"procedure without a BEGIN … END body", block("CREATE PROCEDURE dbo.p AS SET XACT_ABORT ON; BEGIN TRAN; UPDATE t SET a = 1; COMMIT;"), ""},
		{"procedure with a body", block("CREATE PROCEDURE dbo.p AS BEGIN BEGIN TRAN; UPDATE t SET a = 1; COMMIT; END;"), ""},
		{"transaction control before the procedure", block("BEGIN TRAN;\nCREATE PROCEDURE dbo.p AS SELECT 1;"), "BEGIN"},
		{"rebuild after a trigger", block("CREATE TRIGGER tr ON t AFTER INSERT AS BEGIN SELECT 1; END;\nPRAGMA foreign_keys=OFF;\nDROP TABLE parent;"), "PRAGMA foreign_keys"},
		// A dollar-quoted body cannot be misread, so it does not stop the checks.
		{"COMMIT after a $$ function", block("CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END $$ LANGUAGE plpgsql;\nCOMMIT;\nDROP TABLE x;"), "COMMIT"},
		{"BEGIN after a table and a $$ function", block("CREATE TABLE t (a int);\nCREATE FUNCTION f() RETURNS int AS $body$ SELECT 1 $body$ LANGUAGE sql;\nBEGIN;\nCOMMIT;"), "BEGIN"},
		{"COMMIT after a single-quoted function body", block("CREATE FUNCTION f() RETURNS int AS 'SELECT 1' LANGUAGE sql;\nCOMMIT;"), "COMMIT"},
		{"COMMIT after a trigger with no body", block("CREATE TRIGGER tr AFTER INSERT ON t REFERENCING NEW TABLE AS n FOR EACH STATEMENT EXECUTE FUNCTION f();\nCOMMIT;"), "COMMIT"},
		{"t-sql trigger with an AS body", block("CREATE TRIGGER tr ON t AFTER INSERT AS SET NOCOUNT ON; BEGIN TRAN; COMMIT;"), ""},
		// An AS inside parentheses is a cast, not a body; a comment or an E
		// prefix before a quoted body does not hide the quote.
		{"COMMIT after a cast in a function signature", block("CREATE FUNCTION f(a text DEFAULT CAST(1 AS text)) RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql;\nCOMMIT;"), "COMMIT"},
		{"COMMIT after a cast in a trigger condition", block("CREATE TRIGGER tr BEFORE UPDATE ON t FOR EACH ROW WHEN (CAST(old.a AS text) <> 'x') EXECUTE FUNCTION f();\nCOMMIT;"), "COMMIT"},
		{"COMMIT after a block comment before a $$ body", block("CREATE FUNCTION f() RETURNS int AS /* body */ $$ SELECT 1 $$ LANGUAGE sql;\nCOMMIT;"), "COMMIT"},
		{"COMMIT after a line comment before a $$ body", block("CREATE FUNCTION f() RETURNS int AS -- body\n$$ SELECT 1 $$ LANGUAGE sql;\nCOMMIT;"), "COMMIT"},
		{"COMMIT after an escape-string body", block(`CREATE FUNCTION f() RETURNS text AS E'SELECT ''it\'s''' LANGUAGE sql;` + "\nCOMMIT;"), "COMMIT"},
		{"COMMIT after an escape string", block(`INSERT INTO t VALUES (E'it\'s');` + "\nCOMMIT;"), "COMMIT"},
		{"t-sql procedure with parameters and an AS body", block("CREATE PROCEDURE p (@a int) AS SET NOCOUNT ON; BEGIN TRAN; COMMIT;"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := New(liteorm.New(&recQuerier{}, sqlgen.MSSQL))
			err := m.checkStep(t.Context(), Migration{Version: 1, Name: "p", Up: c.body}, dirUp)
			switch {
			case c.refuse == "" && err != nil:
				t.Fatalf("checkStep = %v, want nil", err)
			case c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse)):
				t.Fatalf("checkStep = %v, want a refusal mentioning %q", err, c.refuse)
			}
		})
	}
}

// TestToBool: the dirty flag is read from every form a driver returns a boolean
// column in, and a value it cannot read is an error rather than "clean".
func TestToBool(t *testing.T) {
	type flag bool
	for _, c := range []struct {
		in   any
		want bool
	}{
		{true, true}, {false, false},
		{int64(1), true}, {int64(0), false}, {int64(-1), true},
		{int32(1), true}, {uint8(1), true}, {uint8(0), false},
		{[]byte("1"), true}, {[]byte("0"), false}, {[]byte("true"), true},
		{[]byte{1}, true}, {[]byte{0}, false}, // a raw bit
		{"1", true}, {"0", false}, {"t", true}, {"f", false}, {"TRUE", true}, {"False", false},
	} {
		if got, err := toBool(c.in); err != nil || got != c.want {
			t.Errorf("toBool(%#v) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []any{nil, "", "dirty", []byte{}, []byte("yes"), []byte{2}, 1.0, flag(true), struct{}{}} {
		if got, err := toBool(in); err == nil {
			t.Errorf("toBool(%#v) = %v, want an error", in, got)
		}
	}
}

// TestDefaultRetryPolicy: without WithRetryPolicy, a runner keeps retrying a
// step for the documented 50 attempts, waiting up to 250ms between them.
func TestDefaultRetryPolicy(t *testing.T) {
	m := New(liteorm.New(&recQuerier{}, sqlgen.SQLite))
	if m.retry.MaxAttempts != 50 {
		t.Errorf("default Max = %d, want 50", m.retry.MaxAttempts)
	}
	for attempt, want := range map[int]time.Duration{1: 10 * time.Millisecond, 25: 250 * time.Millisecond, 49: 250 * time.Millisecond} {
		if got := m.retry.Backoff(attempt); got != want {
			t.Errorf("default Backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}
