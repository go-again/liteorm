package orm

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// Predicates that mean different things compare unequal: a quoted name whose
// capitals or spaces count, and a cast that can change the value.
func TestCanonicalSQLKeepsDistinctPredicatesApart(t *testing.T) {
	for _, p := range [][2]string{
		{`"Foo" = 1`, `foo = 1`},
		{`"Foo" = 1`, `"foo" = 1`},
		{`"a b" = 1`, `a b = 1`},
		{`"a.b" = 1`, `a.b = 1`},
		{`"or" = 1`, `or = 1`},
		{`"null" = x`, `null = x`},
		{`"1" = x`, `1 = x`},
		{`x::int = 1`, `x = 1`},
		{`x::numeric(10,2) = 1`, `x = 1`},
		{`x::varchar(2) = 'ab'`, `x = 'ab'`},
		{`x::date = d`, `x = d`},
		{`lower(x)::int = 1`, `lower(x) = 1`},
		{`(a + b)::int = 1`, `a + b = 1`},
		{`x::int = 1`, `x::bigint = 1`},
		{`x::int = ANY (ARRAY[a, b]::int[])`, `x::int = ANY (ARRAY[a, b])`},
	} {
		if samePredicate(p[0], p[1], foldUnquoted) {
			t.Errorf("samePredicate(%s, %s) = true, both %q", p[0], p[1], canonicalSQL(p[0], foldUnquoted))
		}
	}
}

// The text a model writes and the one Postgres stores for it compare equal:
// type names under their aliases, and the casts Postgres adds itself.
func TestCanonicalSQLPostgresCasts(t *testing.T) {
	for _, p := range [][2]string{
		{`x::int = 1`, `((x)::integer = 1)`},
		{`lower(x)::int8 = 1`, `((lower(x))::bigint = 1)`},
		{`x::varchar(2) = 'ab'`, `((x)::character varying(2) = 'ab'::text)`},
		{`x::char = 'a'`, `((x)::character(1) = 'a'::bpchar)`},
		{`at::timestamptz(3) > '2024-01-01'`, `((at)::timestamp(3) with time zone > '2024-01-01'::timestamp with time zone)`},
		{`lower(name) = 'a'`, `(lower((name)::text) = 'a'::text)`},
		{`n > 1.5`, `((n)::numeric > 1.5)`},
		{`n > 1.5`, `((n)::double precision > (1.5)::double precision)`},
		{`"Name" IS NOT NULL`, `("Name" IS NOT NULL)`},
		{`"order" = 1`, `("order" = 1)`},
		{`"größe" > 0`, `(größe > 0)`},
		{`x IN (NULL, 'a')`, `(x = ANY (ARRAY[NULL::text, 'a'::text]))`},
	} {
		if !samePredicate(p[0], p[1], foldUnquoted) {
			t.Errorf("samePredicate(%s, %s) = false: %q vs %q", p[0], p[1], canonicalSQL(p[0], foldUnquoted), canonicalSQL(p[1], foldUnquoted))
		}
	}
}

// An escape string equals the plain literal of its value, which is how Postgres
// reports it, and only where the dialect has escape strings.
func TestCanonicalSQLEscapeStrings(t *testing.T) {
	for _, c := range []struct{ escaped, plain string }{
		{`x = E'a\\b'`, `((x)::text = 'a\b'::text)`},
		{`x = e'a\\b'`, `x = 'a\b'`},
		{`x = E'it\'s' AND y = 1`, `x = 'it''s' AND y = 1`},
		{`x = E'it''s'`, `x = 'it''s'`},
		{`x = E'\\'`, `x = '\'`},
		{`x = E'\b\f\n\r\t'`, "x = '\b\f\n\r\t'"},
		{`x = E'\101\x42\x4g'`, "x = 'AB\x04g'"},
		{`x = E'\xzz\q'`, `x = 'xzzq'`},
		{`x = E'\u00e9\U0001F600\uD83D\uDE00'`, `x = 'é😀😀'`},
		{`x = E'plain'`, `x = 'plain'`},
		{`x = E'-1'::integer`, `x = -1`},
		{`x IN (E'a\\', 'b')`, `((x)::text = ANY (ARRAY['a\'::text, 'b'::text]))`},
	} {
		if !samePredicate(c.escaped, c.plain, foldUnquoted|escapeStrings) {
			t.Errorf("samePredicate(%s, %s) = false: %q vs %q", c.escaped, c.plain, canonicalSQL(c.escaped, foldUnquoted|escapeStrings), canonicalSQL(c.plain, foldUnquoted|escapeStrings))
		}
		if samePredicate(c.escaped, c.plain, foldUnquoted) {
			t.Errorf("without escape strings, samePredicate(%s, %s) = true", c.escaped, c.plain)
		}
	}
	for _, p := range [][2]string{
		{`x = E'a\\b'`, `x = 'a\\b'`},
		{`x = E'a\nb'`, `x = 'a\nb'`},
		{`x = e AND y = 'a'`, `x = 'a'`},
		{`type = 'a'`, `typ = 'a'`},
	} {
		if samePredicate(p[0], p[1], foldUnquoted|escapeStrings) {
			t.Errorf("samePredicate(%s, %s) = true", p[0], p[1])
		}
	}
	// What Postgres refuses, or reads by its version, keeps its text.
	for _, s := range []string{`x = E'open`, `x = E'open\`, `x = E'\u12'`, `x = E'\uD83D'`, `x = E'\uD83Dx'`, `x = E'\uD83D\u0041'`, `x = E'\uDE00'`, `x = E'\000'`, `x = E'\x00'`, `x = E'\v'`} {
		if got := canonicalSQL(s, foldUnquoted|escapeStrings); !strings.HasPrefix(got, "x = e ") {
			t.Errorf("canonicalSQL(%s) = %q, want the prefix kept", s, got)
		}
	}
	for d, want := range map[dialect.Dialect]bool{sqlgen.SQLite: false, sqlgen.Postgres: true, sqlgen.MySQL: false, sqlgen.MSSQL: false} {
		if got := syntaxOf(d)&escapeStrings != 0; got != want {
			t.Errorf("%s reads escape strings = %v, want %v", d.Name(), got, want)
		}
	}
}

// Where a column name matches in any case, quoting it changes nothing.
func TestCanonicalSQLFoldsEveryIdentifier(t *testing.T) {
	for _, p := range [][2]string{
		{`DeletedAt IS NULL`, `([DeletedAt] IS NULL)`},
		{`"DeletedAt" IS NULL`, `deletedat IS NULL`},
		{`[Deleted At] IS NULL`, `"deleted at" IS NULL`},
	} {
		if !samePredicate(p[0], p[1], foldAll) {
			t.Errorf("samePredicate(%s, %s) = false: %q vs %q", p[0], p[1], canonicalSQL(p[0], foldAll), canonicalSQL(p[1], foldAll))
		}
	}
	if samePredicate(`"a b" = 1`, `a b = 1`, foldAll) {
		t.Error("a quoted name with a space compares equal to two words")
	}
}

// Only Postgres folds an unquoted name while it keeps a quoted one, so only
// there are "Name" and name two columns.
func TestFoldingOfDialect(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		same bool
	}{
		{sqlgen.SQLite, true}, {sqlgen.Postgres, false}, {sqlgen.MySQL, true}, {sqlgen.MSSQL, true},
	} {
		if got := samePredicate(`"Name" IS NOT NULL`, `name IS NOT NULL`, syntaxOf(c.d)); got != c.same {
			t.Errorf(`%s: "Name" and name compare equal = %v, want %v`, c.d.Name(), got, c.same)
		}
	}
}

// An IN or BETWEEN inside parentheses is expanded there, never with the text
// before the parenthesis as its left side.
func TestCanonicalSQLNestedComparisons(t *testing.T) {
	for in, want := range map[string]string{
		`ok = (y BETWEEN 1 AND 2)`:   `ok = (y >= 1 and y <= 2)`,
		`coalesce(x IN (1, 2), ok)`:  `coalesce(x = 1 or x = 2, ok)`,
		`x BETWEEN 1 AND (y IN (2))`: `x >= 1 and x <= (y = 2)`,
	} {
		if got := canonicalSQL(in, foldAll); got != want {
			t.Errorf("canonicalSQL(%s) = %q, want %q", in, got, want)
		}
	}
}

var canonicalSeeds = []string{
	`"Foo" = 1`, `[a"b] = 1 AND "x""y" <> 'it''s'`, `größe > 0 OR "Ünï code" IS NULL`, "\xff\xfe = 1",
	`x::int = 1 AND (lower(y))::varchar(3) = 'abc'`, `x IN ('a', 'b') AND y NOT BETWEEN 1 AND 2`,
	`at::timestamp(3) with time zone > '2024-01-01'`, `code = ANY ((ARRAY['a'::character varying])::text[])`,
	`(a OR b) AND "or" = 1`, `x > '-1'::integer`, `x = E'a\\b\'\x41\uD83D\uDE00' AND e = 'b\'`,
}

// A canonical form is its own canonical form, whatever bytes a name holds.
func TestCanonicalSQLIdempotent(t *testing.T) {
	for _, in := range canonicalSeeds {
		for _, fold := range []sqlSyntax{foldUnquoted, foldAll, foldUnquoted | escapeStrings} {
			once := canonicalSQL(in, fold)
			if twice := canonicalSQL(once, fold); twice != once {
				t.Errorf("canonicalSQL(%q) = %q, and of that %q", in, once, twice)
			}
		}
	}
}

// Any text at all has a canonical form: a catalog may hold a predicate in syntax
// the parser doesn't know, which must neither panic nor hang.
func FuzzCanonicalSQL(f *testing.F) {
	for _, s := range canonicalSeeds {
		f.Add(s)
	}
	f.Fuzz(func(_ *testing.T, s string) {
		for _, fold := range []sqlSyntax{foldUnquoted, foldAll, foldUnquoted | escapeStrings} {
			canonicalSQL(canonicalSQL(s, fold), fold)
		}
	})
}
