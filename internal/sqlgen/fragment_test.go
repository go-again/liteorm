package sqlgen_test

import (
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

// TestFragmentPlaceholders: a '?' in a string literal or a quoted identifier
// stays as written, and every other '?' is a placeholder.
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
