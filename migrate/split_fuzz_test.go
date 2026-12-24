package migrate

import (
	"slices"
	"strings"
	"testing"
)

// FuzzSplit checks that split returns what the reference splitter returns, with
// and without BEGIN … END tracking, under each dialect's syntax, for any input.
func FuzzSplit(f *testing.F) {
	for _, seed := range []string{
		"",
		"SELECT 1; SELECT 2",
		"INSERT INTO t VALUES ('a;b', 'it''s'); -- c;\nSELECT \"x;y\", `z;`, [w;v]",
		"SELECT E'a\\'b;c'; SELECT e'\\\\'; SELECT 'x\\';",
		"CREATE FUNCTION f() RETURNS int AS $$ BEGIN RETURN 1; END; $$ LANGUAGE plpgsql; SELECT $1, t$x$1",
		"CREATE FUNCTION g() AS $body$ ; $body$; SELECT $tag$ unterminated",
		"/* a; */ SELECT 1 /* unterminated",
		"CREATE TRIGGER tr AFTER INSERT ON t BEGIN UPDATE t SET x = CASE WHEN a THEN 1 END; END; SELECT 2",
		"CREATE OR REPLACE DEFINER = root@127.0.0.1 PROCEDURE p() BEGIN IF x THEN SELECT 1; END IF; END; SELECT 3",
		"CREATE PROCEDURE p AS SELECT 1; SELECT 2",
		"CREATE PROC p AS BEGIN TRAN; COMMIT; END; GO",
		"CREATE TRIGGER t REFERENCING NEW TABLE AS n FOR EACH ROW BEGIN SELECT CAST(x AS int); END CASE; END;",
		"CREATE FUNCTION f() RETURNS int AS 'select 1;' LANGUAGE sql; SELECT 2",
		"BEGIN; END; begin transaction; end work",
		"SELECT 'ünïcödé;' ; SELECT \"ü\"; -- ü\n/* ü */ SELECT 1",
		"SELECT /*+ INDEX(t i) */ 1; /*!40101 SET x=1 */; /*!*/; # it's; a note\nSELECT 2 -- tail\n;",
		"/* a /* b */ ; c */ SELECT 1; SELECT ARRAY['a]'][1]; SELECT [x;y]",
		"CREATE TABLE a (x int)\nGO\n  go  \r\nCREATE PROC p AS SELECT 1; SELECT 2\nGo\n'\nGO\n'; /*\nGO\n*/ GOTO x",
		"/* unterminated /* nested */",
		"/*M!100100 CREATE TABLE a (x int) */; /*M! ; */ SELECT 1 /*m! + 1 */ /*M! unterminated",
		"SELECT a -- note; x\n, b /* c */ # d; e\nFROM t --f\n; SELECT 1 # g",
		`SELECT 'it\'s; x', "a\"; b", 'c\\'; SELECT E'\'; y', ` + "`d\\`" + `; SELECT '\\\'';`,
	} {
		f.Add(seed)
	}
	syntaxes := []syntax{
		{},                     // no dialect
		{brackets: true},       // SQLite
		{nestedComments: true}, // Postgres
		{hashComments: true, execComments: true, backslashes: true},                    // MySQL
		{hashComments: true, execComments: true},                                       // MySQL with NO_BACKSLASH_ESCAPES
		{hashComments: true, execComments: true, mariaDBExec: true, backslashes: true}, // MariaDB
		{nestedComments: true, brackets: true, batches: true},                          // SQL Server
		{true, true, true, true, true, true, true},
	}
	f.Fuzz(func(t *testing.T, sql string) {
		for _, syn := range syntaxes {
			for _, blocks := range []bool{true, false} {
				got, gotBody, gotSeps := split(sql, blocks, syn)
				want, wantBody, wantSeps := splitReference(sql, blocks, syn)
				if !slices.Equal(got, want) || gotBody != wantBody || !slices.Equal(gotSeps, wantSeps) {
					t.Fatalf("split(%q, %v, %+v) = %q, %d, %v; reference = %q, %d, %v", sql, blocks, syn, got, gotBody, gotSeps, want, wantBody, wantSeps)
				}
			}
		}
	})
}

// splitReference is a single-function implementation of split's contract, the
// oracle FuzzSplit checks split against.
func splitReference(sql string, blocks bool, syn syntax) (stmts []piece, body int, seps []span) {
	var b strings.Builder
	body = -1
	r := []rune(sql)
	n := len(r)
	var run strings.Builder // the statement's text as it runs: no line comments
	start, end := -1, 0     // the run text from its first token to its last

	// Per-statement block tracking for CREATE TRIGGER/PROCEDURE/FUNCTION bodies.
	words := 0         // words seen in the current statement
	kind := kindNone   // where the CREATE prefix parse is
	blockBody := false // the statement creates a trigger, procedure or function
	depth := 0         // open BEGIN/CASE levels inside such a body
	afterEnd := false  // the last token was END (comments and whitespace aside)
	prev := ""         // the previous word of the statement
	misread := false   // the statement's body is one the split may misread
	parens := 0        // open parentheses in the current statement

	flush := func() {
		if start >= 0 {
			stmts = append(stmts, piece{run.String()[start:end], strings.TrimSpace(b.String())})
			if misread && body < 0 {
				body = len(stmts) - 1
			}
		}
		b.Reset()
		run.Reset()
		start = -1
		words, kind, blockBody, depth, afterEnd, prev, misread, parens = 0, kindNone, false, 0, false, "", false, 0
	}
	// comment returns the end of the block comment at r[i].
	comment := func(i int) int {
		level := 0
		for i < n {
			if i+1 < n && r[i] == '/' && r[i+1] == '*' && (level == 0 || syn.nestedComments) {
				level++
				i += 2
			} else if i+1 < n && r[i] == '*' && r[i+1] == '/' {
				level--
				i += 2
				if level == 0 {
					return i
				}
			} else {
				i++
			}
		}
		return n
	}
	// skip returns the first position at or after i outside whitespace and
	// comments.
	skip := func(i int) int {
		for i < n {
			if r[i] == ' ' || r[i] == '\t' || r[i] == '\n' || r[i] == '\r' {
				i++
			} else if i+1 < n && r[i] == '-' && r[i+1] == '-' || r[i] == '#' && syn.hashComments {
				for i < n && r[i] != '\n' {
					i++
				}
			} else if i+1 < n && r[i] == '/' && r[i+1] == '*' {
				i = comment(i)
			} else {
				return i
			}
		}
		return n
	}
	next := func(i int) string {
		i = skip(i)
		j := i
		for j < n && isWordRune(r[j]) {
			j++
		}
		return strings.ToLower(string(r[i:j]))
	}

	for i := 0; i < n; {
		c := r[i]
		if syn.batches && (i == 0 || r[i-1] == '\n') {
			line := i
			for line < n && r[line] != '\n' {
				line++
			}
			if strings.EqualFold(strings.TrimRight(strings.TrimLeft(string(r[i:line]), " \t"), " \t\r"), "go") {
				flush()
				seps = append(seps, span{i, line})
				i = line
				continue
			}
		}
		from := i
		switch {
		case i+1 < n && c == '-' && r[i+1] == '-' || c == '#' && syn.hashComments:
			for i < n && r[i] != '\n' {
				i++
			}
			continue
		case isWordRune(c) && (i == 0 || !isWordRune(r[i-1])):
			j := i
			for j < n && isWordRune(r[j]) {
				j++
			}
			w := strings.ToLower(string(r[i:j]))
			b.WriteString(string(r[i:j]))
			i = j
			words++
			endCase := afterEnd && w == "case"
			afterEnd = w == "end"
			switch {
			case words == 1:
				if blocks && w == "create" {
					kind = kindStart
				}
			case kind != kindNone:
				kind, blockBody = createPrefix(kind, w, nextRune(r, i))
			case !blockBody:
			case w == "as" && depth == 0 && parens == 0 && prev != "table" && prev != "row":
				// AS starts the body, unless it names a transition table
				// (REFERENCING NEW TABLE AS n) or its body is quoted. An AS
				// inside parentheses is a cast or an alias, never a body.
				if !quotedBody(r, skip(i)) {
					misread = true
				}
			case w == "begin":
				switch next(i) {
				case "tran", "transaction", "distributed", "work", "dialog", "conversation":
				default:
					depth, misread = depth+1, true
				}
			case w == "case":
				if !endCase {
					depth, misread = depth+1, true
				}
			case w == "end" && depth > 0:
				switch next(i) {
				case "if", "loop", "while", "repeat":
				default:
					depth--
				}
			}
			prev = w
		case c == '/' && i+1 < n && r[i+1] == '*':
			i = comment(i)
			text := string(r[from:i])
			mark := "/*!"
			if syn.mariaDBExec && strings.HasPrefix(text, "/*M!") {
				mark = "/*M!"
			} else if !syn.execComments || !strings.HasPrefix(text, mark) {
				b.WriteRune(' ') // keep a token boundary where the comment was
				run.WriteString(text)
				continue
			}
			inner := strings.TrimLeft(strings.TrimSuffix(strings.TrimPrefix(text, mark), "*/"), "0123456789")
			b.WriteString(" " + inner + " ")
			afterEnd = false
		case c == '\'' || c == '"' && syn.backslashes:
			afterEnd = false
			escapes := c == '\'' && escapeString(r, i) || syn.backslashes
			b.WriteRune(c)
			i++
			for i < n {
				b.WriteRune(r[i])
				if escapes && r[i] == '\\' && i+1 < n {
					b.WriteRune(r[i+1])
					i += 2
					continue
				}
				if r[i] == c {
					if i+1 < n && r[i+1] == c { // a doubled quote
						b.WriteRune(r[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '"' || c == '`' || c == '[' && syn.brackets:
			afterEnd = false
			closer := c
			if c == '[' {
				closer = ']'
			}
			b.WriteRune(c)
			i++
			for i < n {
				b.WriteRune(r[i])
				if r[i] == closer {
					i++
					break
				}
				i++
			}
		case c == '$':
			afterEnd = false
			if tn := dollarTag(r, i); tn > 0 {
				tag := string(r[i : i+tn])
				b.WriteString(tag)
				i += len([]rune(tag))
				for i < n {
					if r[i] == '$' && hasRunePrefix(r[i:], tag) {
						b.WriteString(tag)
						i += len([]rune(tag))
						break
					}
					b.WriteRune(r[i])
					i++
				}
			} else {
				b.WriteRune(c)
				i++
			}
		case c == ';' && depth > 0:
			b.WriteRune(c)
			afterEnd = false
			i++
		case c == ';':
			i++
			flush()
			continue
		default:
			switch c {
			case '(':
				parens++
			case ')':
				parens--
			}
			b.WriteRune(c)
			space := c == ' ' || c == '\t' || c == '\n' || c == '\r'
			afterEnd = afterEnd && space
			i++
			if space {
				run.WriteRune(c)
				continue
			}
		}
		if start < 0 {
			start = run.Len()
		}
		run.WriteString(string(r[from:i]))
		end = run.Len()
	}
	flush()
	return stmts, body, seps
}
