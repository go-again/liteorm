package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// protoServer is a driver that notes what it is asked. The type of the one column of a
// result is the last word of the query, and a query with "raw" in it can't be prepared.
type protoServer struct {
	log  []string
	open int // the statements that are open
}

func (s *protoServer) Connect(context.Context) (driver.Conn, error) { return &protoConn{s}, nil }
func (s *protoServer) Driver() driver.Driver                        { return nil }

type protoConn struct{ s *protoServer }

func (c *protoConn) Close() error              { return nil }
func (c *protoConn) Begin() (driver.Tx, error) { return c, nil }
func (c *protoConn) Commit() error             { return nil }
func (c *protoConn) Rollback() error           { return nil }
func (c *protoConn) Prepare(query string) (driver.Stmt, error) {
	if strings.HasPrefix(query, "SELECT raw") {
		c.s.log = append(c.s.log, "refused "+query)
		return nil, errors.New("can't be prepared")
	}
	c.s.open++
	return &protoStmt{c.s, query}, nil
}
func (c *protoConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.s.log = append(c.s.log, "text "+query)
	return &protoRows{typ: lastWord(query)}, nil
}

type protoStmt struct {
	s     *protoServer
	query string
}

func (st *protoStmt) Close() error                               { st.s.open--; return nil }
func (st *protoStmt) NumInput() int                              { return -1 }
func (st *protoStmt) Exec([]driver.Value) (driver.Result, error) { return nil, errors.New("no Exec") }
func (st *protoStmt) Query([]driver.Value) (driver.Rows, error) {
	st.s.log = append(st.s.log, "prepared "+st.query)
	return &protoRows{typ: lastWord(st.query), stmt: st, open: st.s.open}, nil
}

type protoRows struct {
	typ  string
	stmt *protoStmt
	open int
	n    int
}

func (r *protoRows) Columns() []string                     { return []string{"v"} }
func (r *protoRows) ColumnTypeDatabaseTypeName(int) string { return r.typ }
func (r *protoRows) Close() error {
	if r.stmt != nil && r.stmt.s.open != r.open {
		return errors.New("the statement was closed before its rows")
	}
	return nil
}
func (r *protoRows) Next(dest []driver.Value) error {
	if r.n++; r.n > 2 {
		return io.EOF
	}
	dest[0] = int64(r.n)
	return nil
}

func lastWord(s string) string { return s[slices.Index([]byte(s+" "), ' ')+1:] }

// TestRoundedResults: a query without arguments is prepared until its result is known to
// have no column that the driver rounds, and its statement is closed with the rows.
func TestRoundedResults(t *testing.T) {
	ctx := t.Context()
	s := &protoServer{}
	db := sql.OpenDB(s)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	p := NewPool(db, Config{Dialect: sqlgen.MySQL, OneResult: true, Rounds: func(typ string) bool { return typ == "FLOAT" }})

	read := func(q liteorm.Querier, query string, all bool, args ...any) {
		t.Helper()
		rows, err := q.Query(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for (all || n == 0) && rows.Next() {
			n++
		}
		if err := errors.Join(rows.Err(), rows.Close(), rows.Close()); err != nil {
			t.Error(err)
		}
		if s.open != 0 {
			t.Errorf("%d statements are open after the rows of %q", s.open, query)
		}
	}
	each := func(what string, q liteorm.Querier, text string) {
		t.Helper()
		s.log = nil
		for _, all := range []bool{true, false} {
			read(q, "SELECT FLOAT", all)
			read(q, "SELECT INT"+text, all)
			read(q, "SELECT raw"+text, all)
			read(q, "CALL FLOAT", all)
		}
		want := []string{
			"prepared SELECT FLOAT", "prepared SELECT INT" + text, "refused SELECT raw" + text, "text SELECT raw" + text, "text CALL FLOAT",
			"prepared SELECT FLOAT", "text SELECT INT" + text, "text SELECT raw" + text, "text CALL FLOAT",
		}
		if !slices.Equal(s.log, want) {
			t.Errorf("%s:\n got %q\nwant %q", what, s.log, want)
		}
	}
	each("the pool", p, "")
	if err := p.RunOnConn(ctx, func(q liteorm.Querier) error { each("a connection", q, "EGER"); return nil }); err != nil {
		t.Fatal(err)
	}
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	each("a transaction", tx, "8")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	s.log = nil
	read(p, "SELECT INT8", true)
	if want := []string{"text SELECT INT8"}; !slices.Equal(s.log, want) {
		t.Errorf("a text known from a transaction: %q, want %q", s.log, want)
	}
	for i := range 2*maxPlain + 1 {
		p.exact.setPlain(strconv.Itoa(i))
	}
	if n := len(p.exact.plain); n > maxPlain {
		t.Errorf("%d texts are remembered, more than %d", n, maxPlain)
	}

	s.log = nil
	off := NewPool(db, Config{Dialect: sqlgen.MySQL})
	read(off, "SELECT FLOAT", true)
	if want := []string{"text SELECT FLOAT"}; !slices.Equal(s.log, want) {
		t.Errorf("without Rounds: %q, want %q", s.log, want)
	}
}

func TestCountsProblems(t *testing.T) {
	for text, want := range map[string]bool{
		"SELECT @@warning_count": true, "SELECT @@SESSION.Error_Count AS n": true,
		"SELECT @@sql_mode": false, "SELECT warning_count FROM t": false,
	} {
		if got := countsProblems(text); got != want {
			t.Errorf("countsProblems(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestIsSelect(t *testing.T) {
	for text, want := range map[string]bool{
		"SELECT 1": true, " \n(select 1) UNION (SELECT 2)": true, "WITH x AS (SELECT 1) SELECT * FROM x": true, "TABLE t": true, "VALUES ROW(1)": true,
		"/* list */ -- all\n# of them\n (SELECT 1)": true, "/*": false, "-1": false,
		"SELECT": false, "": false, "SELECTED x": false, "CALL p()": false, "SHOW TABLES": false, "/* c */ SHOW TABLES": false, "INSERT INTO t SELECT 1": false,
	} {
		if got := isSelect(text, sqlgen.MySQL.Features()); got != want {
			t.Errorf("isSelect(%q) = %v, want %v", text, got, want)
		}
	}
}
