package sqlgen_test

import (
	"strconv"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// where renders frag as the WHERE clause of a SELECT and returns the clause.
func where(t *testing.T, d dialect.Dialect, frag string) string {
	t.Helper()
	q, _, err := sqlgen.Select{Table: "t", Projection: []string{"1"}, Where: []sqlgen.Expr{{SQL: frag}}}.Build(d)
	if err != nil {
		t.Fatalf("%s: %v", frag, err)
	}
	_, w, _ := strings.Cut(q, " WHERE ")
	return w
}

// TestFragmentPlaceholders: a '?' in a string literal, a quoted identifier or a
// comment stays as written, and every other '?' is a placeholder.
func TestFragmentPlaceholders(t *testing.T) {
	for _, c := range []struct{ frag, postgres, mssql string }{
		{`note = '?' AND id = ?`, `note = '?' AND id = $1`, `note = '?' AND id = @p1`},
		{`note = 'it''s ?' AND id = ?`, `note = 'it''s ?' AND id = $1`, `note = 'it''s ?' AND id = @p1`},
		{`note = '' AND id = ?`, `note = '' AND id = $1`, `note = '' AND id = @p1`},
		{`"we?ird" = ?`, `"we?ird" = $1`, `"we?ird" = @p1`},
		{`"a""?" = ?`, `"a""?" = $1`, `"a""?" = @p1`},
		{"`we?ird` = ?", "`we?ird` = $1", "`we?ird` = @p1"},
		// Brackets quote an identifier on SQL Server and subscript an array on
		// Postgres.
		{`[we?ird] = ?`, `[we$1ird] = $2`, `[we?ird] = @p1`},
		{`[a]]?] = ?`, `[a]]$1] = $2`, `[a]]?] = @p1`},
		{`tags[?] = ?`, `tags[$1] = $2`, `tags[?] = @p1`},
		// A backslash escapes a quote in an escape string only.
		{`p = 'C:\' AND id = ? AND q = ''`, `p = 'C:\' AND id = $1 AND q = ''`, `p = 'C:\' AND id = @p1 AND q = ''`},
		{`p = E'\'?' AND id = ? AND q = 'x'`, `p = E'\'?' AND id = $1 AND q = 'x'`, `p = E'\'?' AND id = @p1 AND q = 'x'`},
		{`type'\' = ? AND q = ''`, `type'\' = $1 AND q = ''`, `type'\' = @p1 AND q = ''`},
		// A quote that never closes, or that is in a comment, opens nothing.
		{`it's = ?`, `it's = $1`, `it's = @p1`},
		{"a = 1 -- don't\n AND id = ? AND q = 'x'", "a = 1 -- don't\n AND id = $1 AND q = 'x'", "a = 1 -- don't\n AND id = @p1 AND q = 'x'"},
		{`/* don't */ id = ? AND q = 'x'`, `/* don't */ id = $1 AND q = 'x'`, `/* don't */ id = @p1 AND q = 'x'`},
		{"a = 1 -- why?\n AND id = ?", "a = 1 -- why?\n AND id = $1", "a = 1 -- why?\n AND id = @p1"},
		{`/* a? /* b? */ c? */ id = ?`, `/* a? /* b? */ c? */ id = $1`, `/* a? /* b? */ c? */ id = @p1`},
		{`id = ? /* open?`, `id = $1 /* open?`, `id = @p1 /* open?`},
		{`a - ? / ? = ?`, `a - $1 / $2 = $3`, `a - @p1 / @p2 = @p3`},
		// A dollar-quoted string; a numbered parameter or a word with a $ is none.
		{`p = $$it's ?$$ AND id = ?`, `p = $$it's ?$$ AND id = $1`, `p = $$it's ?$$ AND id = @p1`},
		{`p = $t$a? $$ b?$t$ AND id = ?`, `p = $t$a? $$ b?$t$ AND id = $1`, `p = $t$a? $$ b?$t$ AND id = @p1`},
		{`a$b$ = ? AND a$b$ = ?`, `a$b$ = $1 AND a$b$ = $2`, `a$b$ = @p1 AND a$b$ = @p2`},
		{`p = $x AND id = ?`, `p = $x AND id = $1`, `p = $x AND id = @p1`},
		{`q = '--' AND id = ?`, `q = '--' AND id = $1`, `q = '--' AND id = @p1`},
	} {
		if got := where(t, sqlgen.Postgres, c.frag); got != c.postgres {
			t.Errorf("postgres: %s\n got %s\nwant %s", c.frag, got, c.postgres)
		}
		if got := where(t, sqlgen.MSSQL, c.frag); got != c.mssql {
			t.Errorf("mssql: %s\n got %s\nwant %s", c.frag, got, c.mssql)
		}
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL} {
			if got := where(t, d, c.frag); got != c.frag {
				t.Errorf("%s: %s\n got %s\nwant it unchanged", d.Name(), c.frag, got)
			}
		}
	}
}

// TestFragmentLiteralQuestionMark: "??" writes one '?' of the SQL itself, in
// every clause, and in a literal, a quoted identifier or a comment it is two.
func TestFragmentLiteralQuestionMark(t *testing.T) {
	for frag, want := range map[string]string{
		`data ?? 'k' AND id = ?`:       `data ? 'k' AND id = $1`,
		`data ??| ? AND data ??& ?`:    `data ?| $1 AND data ?& $2`,
		`data ?? ?`:                    `data ? $1`,
		`data ???`:                     `data ?$1`,
		`a = '??' AND "??" = ? /*??*/`: `a = '??' AND "??" = $1 /*??*/`,
	} {
		if got := where(t, sqlgen.Postgres, frag); got != want {
			t.Errorf("%s\n got %s\nwant %s", frag, got, want)
		}
		// Text rendered with markers renders the same in the statement around it.
		if got := where(t, sqlgen.Postgres, where(t, sqlgen.MarkerDialect{Dialect: sqlgen.Postgres}, frag)); got != want {
			t.Errorf("nested: %s\n got %s\nwant %s", frag, got, want)
		}
	}
	// A list without parameters takes the operator in either spelling.
	for _, op := range []string{"?", "??"} {
		s := sqlgen.Select{Table: "t", DistinctOn: []string{"a " + op + " 'k'"}, Projection: []string{"b " + op + " 'k'", "c"},
			GroupBy: []string{"d " + op + " 'k'"}, OrderBy: []string{"e " + op + " 'k'", "f"}, Where: []sqlgen.Expr{{SQL: "id = ?", Args: []any{1}}}}
		want := `SELECT DISTINCT ON (a ? 'k') b ? 'k', c FROM "t" WHERE id = $1 GROUP BY d ? 'k' ORDER BY e ? 'k', f`
		if got, _, err := s.Build(sqlgen.Postgres); err != nil || got != want {
			t.Errorf("lists with %s: %v\n got %s\nwant %s", op, err, got, want)
		}
		if got, _, err := s.Build(sqlgen.MarkerDialect{Dialect: sqlgen.Postgres}); err != nil || strings.Count(got, "??") != 4 {
			t.Errorf("nested lists with %s: %v, %s", op, err, got)
		}
	}
}

// TestFragmentDialectComments: what is a comment depends on the dialect. '#'
// starts one on MySQL, and -- only before whitespace, where the server runs a /*! … */ and MariaDB a /*M! … */
// too.
func TestFragmentDialectComments(t *testing.T) {
	mark := func(d dialect.Dialect, text string) int {
		n := 0
		for n < 10 {
			if _, _, err := sqlgen.RenderMarkers(d, text, make([]any, n)); err == nil {
				return n
			}
			n++
		}
		return -1
	}
	for _, c := range []struct {
		text                                    string
		postgres, sqlite, mysql, mariadb, mssql int
	}{
		{"a = ? # b?\n AND c = ?", 3, 3, 2, 2, 3},
		{"a = ? AND b--1 = ? AND c = ? -- d?", 1, 1, 3, 3, 1},
		{`a = ? /*! AND b = ? */`, 1, 1, 2, 2, 1},
		{`a = ? /*M! AND b = ? */`, 1, 1, 1, 2, 1},
		{`a = ? /* b? /* c? */ d = ? */`, 1, 2, 2, 2, 1},
	} {
		for name, x := range map[string]struct {
			d    dialect.Dialect
			want int
		}{
			"postgres": {sqlgen.Postgres, c.postgres}, "sqlite": {sqlgen.SQLite, c.sqlite}, "mysql": {sqlgen.MySQL, c.mysql},
			"mariadb": {sqlgen.MySQLFor(sqlgen.MySQLServer{MariaDBComments: true}), c.mariadb}, "mssql": {sqlgen.MSSQL, c.mssql},
		} {
			if got := mark(x.d, c.text); got != x.want {
				t.Errorf("%s: %q has %d markers, want %d", name, c.text, got, x.want)
			}
		}
	}
}

// numbered renders the dialect it wraps with numbered placeholders, $1, $2, …,
// so a test sees which '?' of a fragment became which parameter.
type numbered struct{ dialect.Dialect }

func (numbered) AppendPlaceholder(b []byte, n int) []byte {
	return strconv.AppendInt(append(b, '$'), int64(n), 10)
}

// TestFragmentBackslashEscapes: under dialect.FeatBackslashEscapes a backslash
// escapes the next character of a '…' or "…" string, so an escaped quote does
// not end it; without the flag (NO_BACKSLASH_ESCAPES) the backslash is text and
// the quote closes the literal.
func TestFragmentBackslashEscapes(t *testing.T) {
	escapes := numbered{sqlgen.MySQL}
	plain := numbered{sqlgen.MySQLFor(sqlgen.MySQLServer{NoBackslashEscapes: true})}
	if !sqlgen.MySQL.Features().Has(dialect.FeatBackslashEscapes) || plain.Features().Has(dialect.FeatBackslashEscapes) {
		t.Fatal("FeatBackslashEscapes is not set by MySQLServer.NoBackslashEscapes")
	}
	for _, c := range []struct{ frag, escapes, plain string }{
		{`note = 'it\'s ?' AND id = ?`, `note = 'it\'s ?' AND id = $1`, `note = 'it\'s $1' AND id = $2`},
		{`note = 'a\\' AND id = ? AND q = 'x'`, `note = 'a\\' AND id = $1 AND q = 'x'`, `note = 'a\\' AND id = $1 AND q = 'x'`},
		{`note = '\\\'' AND id = ? AND q = 'x'`, `note = '\\\'' AND id = $1 AND q = 'x'`, `note = '\\\'' AND id = ? AND q = 'x'`},
		{`note = 'it''s \'?' AND id = ?`, `note = 'it''s \'?' AND id = $1`, `note = 'it''s \'$1' AND id = $2`},
		{`note = "it\"s ?" AND id = ?`, `note = "it\"s ?" AND id = $1`, `note = "it\"s $1" AND id = $2`},
		// A backtick identifier takes no escapes.
		{"`a\\` = ? AND q = 'x'", "`a\\` = $1 AND q = 'x'", "`a\\` = $1 AND q = 'x'"},
		{"`a\\` = ? AND `b` = ?", "`a\\` = $1 AND `b` = $2", "`a\\` = $1 AND `b` = $2"},
	} {
		if got := where(t, escapes, c.frag); got != c.escapes {
			t.Errorf("backslash escapes: %s\n got %s\nwant %s", c.frag, got, c.escapes)
		}
		if got := where(t, plain, c.frag); got != c.plain {
			t.Errorf("NO_BACKSLASH_ESCAPES: %s\n got %s\nwant %s", c.frag, got, c.plain)
		}
	}
	// The count of markers a whole statement has.
	const stmt = `SELECT 'it\'s ?' FROM t WHERE id = ?`
	if _, _, err := sqlgen.RenderMarkers(sqlgen.MySQL, stmt, []any{1}); err != nil {
		t.Errorf("one marker under backslash escapes: %v", err)
	}
	if _, _, err := sqlgen.RenderMarkers(plain.Dialect, stmt, []any{1, 2}); err != nil {
		t.Errorf("two markers under NO_BACKSLASH_ESCAPES: %v", err)
	}
}

// TestBuildRejectsNUL: a NUL byte anywhere in the text of a statement is an
// error, whatever clause it came from.
func TestBuildRejectsNUL(t *testing.T) {
	bad := []sqlgen.Expr{{SQL: "a = 1\x00 OR 1 = 1"}}
	for name, s := range map[string]interface {
		Build(dialect.Dialect) (string, []any, error)
	}{
		"select where": sqlgen.Select{Table: "t", Where: bad},
		"select order": sqlgen.Select{Table: "t", OrderBy: []string{"a\x00"}},
		"update where": sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "a", Arg: 1}}, Where: bad},
		"update set":   sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "a", SQL: "1\x00"}}},
		"delete where": sqlgen.Delete{Table: "t", Where: bad},
		"insert table": sqlgen.Insert{Table: "t\x00", Columns: []string{"a"}, Rows: [][]any{{1}}},
	} {
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
			if q, _, err := s.Build(d); err == nil || !strings.Contains(err.Error(), "NUL") {
				t.Errorf("%s on %s = %q, %v; want a NUL error", name, d.Name(), q, err)
			}
		}
	}
	if _, _, err := (sqlgen.Select{Table: "t", Where: []sqlgen.Expr{{SQL: "a = ?", Args: []any{"x\x00y"}}}}).Build(sqlgen.SQLite); err != nil {
		t.Errorf("a NUL in a bound value: %v", err)
	}
}

// TestRawConditions: a raw condition is in parentheses next to another one and keeps its
// text alone, and a comment that ends a raw fragment leaves out nothing after it.
func TestRawConditions(t *testing.T) {
	raw := func(frag string, args ...any) sqlgen.Expr {
		return sqlgen.Expr{SQL: frag, Args: args, Raw: true}
	}
	own := sqlgen.Expr{SQL: "o = ?", Args: []any{9}}
	or := raw("a = ? OR a = ?", 1, 2)
	sel := func(where ...sqlgen.Expr) sqlgen.Select {
		return sqlgen.Select{Table: "t", Projection: []string{"1"}, Where: where, OrderBy: []string{"a"}}
	}
	both := sqlgen.Select{Table: "t", Projection: []string{"1"}, Joins: []sqlgen.Expr{raw("JOIN u ON x = y -- u")},
		Where: []sqlgen.Expr{own}, GroupBy: []string{"b -- each"}, Having: []sqlgen.Expr{or, raw("c IN ?", []int{3, 4})}}
	for _, tc := range []struct {
		name string
		st   interface {
			Build(dialect.Dialect) (string, []any, error)
		}
		d    dialect.Dialect
		want string
	}{
		{"alone", sel(or), sqlgen.Postgres, `SELECT 1 FROM "t" WHERE a = $1 OR a = $2 ORDER BY a`},
		{"first", sel(or, own), sqlgen.Postgres, `SELECT 1 FROM "t" WHERE (a = $1 OR a = $2) AND o = $3 ORDER BY a`},
		{"last", sel(own, or), sqlgen.Postgres, `SELECT 1 FROM "t" WHERE o = $1 AND (a = $2 OR a = $3) ORDER BY a`},
		{"two raw", sel(or, raw("b")), sqlgen.Postgres, `SELECT 1 FROM "t" WHERE (a = $1 OR a = $2) AND (b) ORDER BY a`},
		{"every clause", both, sqlgen.Postgres, `SELECT 1 FROM "t" JOIN u ON x = y -- u` + "\n" + ` WHERE o = $1 GROUP BY b -- each` + "\n" + ` HAVING (a = $2 OR a = $3) AND (c IN ($4, $5))`},
		{"update", sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "a", SQL: "1 -- one"}}, Where: []sqlgen.Expr{or, own}}, sqlgen.Postgres,
			`UPDATE "t" SET "a" = 1 -- one` + "\n" + ` WHERE (a = $1 OR a = $2) AND o = $3`},
		{"delete", sqlgen.Delete{Table: "t", Where: []sqlgen.Expr{or, own}}, sqlgen.Postgres, `DELETE FROM "t" WHERE (a = $1 OR a = $2) AND o = $3`},
		{"comment", sel(raw("a -- b"), own), sqlgen.SQLite, `SELECT 1 FROM "t" WHERE (a -- b` + "\n" + `) AND o = ? ORDER BY a`},
		{"comment alone", sel(raw("a -- b")), sqlgen.SQLite, `SELECT 1 FROM "t" WHERE a -- b` + "\n" + ` ORDER BY a`},
		{"closed comments", sel(raw("a -- b\n"), raw("a /* b */")), sqlgen.SQLite, `SELECT 1 FROM "t" WHERE (a -- b` + "\n" + `) AND (a /* b */) ORDER BY a`},
		{"hash comment", sel(raw("a # b")), sqlgen.MySQL, "SELECT 1 FROM `t` WHERE a # b\n ORDER BY a"},
		{"hash operator", sel(raw("a # b")), sqlgen.Postgres, `SELECT 1 FROM "t" WHERE a # b ORDER BY a`},
	} {
		if q, _, err := tc.st.Build(tc.d); err != nil || q != tc.want {
			t.Errorf("%s: %s, %v\nwant %s", tc.name, q, err, tc.want)
		}
	}
}

func TestBlank(t *testing.T) {
	for _, tt := range []struct {
		text string
		d    dialect.Dialect
		want bool
	}{
		{"", sqlgen.SQLite, true},
		{" \r\n\t;; ", sqlgen.SQLite, true},
		{"-- SELECT 1", sqlgen.SQLite, true},
		{"-- a\n/* b; */ ;", sqlgen.SQLite, true},
		{"/* open", sqlgen.SQLite, true},
		{"/* a */ SELECT 1", sqlgen.SQLite, false},
		{"-- a\nSELECT 1", sqlgen.SQLite, false},
		{"-1", sqlgen.SQLite, false},
		{"# a", sqlgen.SQLite, false},
		{"# a", sqlgen.MySQL, true},
		{"/*!40101 SET NAMES utf8 */", sqlgen.MySQL, false},
		{"/* a /* b */ */", sqlgen.Postgres, true},
		{"SELECT 1", sqlgen.Postgres, false},
	} {
		if got := sqlgen.Blank(tt.text, tt.d.Features()); got != tt.want {
			t.Errorf("Blank(%q) on %s = %v, want %v", tt.text, tt.d.Name(), got, tt.want)
		}
	}
}
