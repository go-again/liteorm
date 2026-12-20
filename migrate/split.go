package migrate

import (
	"errors"
	"strings"
)

// statement is one statement of a step: sql is what runs, and checks are the
// statements the refusal checks look at, which is sql itself or, for a goose
// StatementBegin … StatementEnd block, the statements inside the block.
//
// checks[body:] start at the block's first CREATE TRIGGER, PROCEDURE or
// FUNCTION with a body the splitter may misread (see splitPlain). That body may
// hold transaction control that runs only when the object fires or is called,
// and a block is often marked because the splitter would misread where the
// body ends, so the transaction-control checks skip those statements. body is
// len(checks) when there is no such statement.
type statement struct {
	sql    string
	checks []string
	body   int
}

var (
	errNoStatementEnd    = errors.New("a StatementBegin marker has no matching StatementEnd")
	errStrayStatementEnd = errors.New("a StatementEnd marker has no matching StatementBegin")
)

// splitStatements returns the statements of a migration body as they run (see
// parseStatements). A body with unmatched statement markers, which checkStep
// refuses before any step runs, yields the statements read so far.
func splitStatements(sql string) []string {
	stmts, _ := parseStatements(sql)
	var out []string
	for _, s := range stmts {
		out = append(out, s.sql)
	}
	return out
}

// parseStatements splits a migration body into its statements, so each runs as
// its own Exec (MySQL/MSSQL can't always run a multi-statement Exec).
//
// Lines between goose's -- +goose StatementBegin and -- +goose StatementEnd (or
// sql-migrate's -- +migrate StatementBegin / StatementEnd) form one statement,
// run verbatim without its trailing ';'; the refusal checks see each statement
// inside it (see statement). As in goose, the markers are read line by line,
// whatever precedes them, so a marker line inside a string or a dollar-quoted
// body is still a marker, and a StatementBegin without its StatementEnd (or the
// reverse) is an error. The rest of the body is split by splitPlain.
func parseStatements(sql string) ([]statement, error) {
	var out []statement
	var lines []string
	inBlock := false
	flush := func() {
		text := strings.Join(lines, "\n")
		lines = lines[:0]
		subs, body := splitPlain(text)
		if !inBlock {
			for _, s := range subs {
				out = append(out, statement{sql: s, checks: []string{s}, body: 1})
			}
			return
		}
		if body < 0 {
			body = len(subs)
		}
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), ";"))
		if s != "" {
			out = append(out, statement{sql: s, checks: subs, body: body})
		}
	}
	for ln := range strings.SplitSeq(sql, "\n") {
		if t := strings.TrimLeft(ln, " \t"); strings.HasPrefix(t, "--") {
			switch ann, _ := parseAnnotation(t[2:]); ann {
			case annStatementBegin:
				if inBlock {
					return out, errNoStatementEnd
				}
				flush()
				inBlock = true
				continue
			case annStatementEnd:
				if !inBlock {
					return out, errStrayStatementEnd
				}
				flush()
				inBlock = false
				continue
			}
		}
		lines = append(lines, ln)
	}
	if inBlock {
		return out, errNoStatementEnd
	}
	flush()
	return out, nil
}

// splitPlain splits SQL into statements on top-level ';'. It is quote- and
// comment-aware: it ignores ';' inside single-quoted strings, quoted
// identifiers ("..." / `...` / [...]), line (`--`) and block (`/* */`)
// comments, and Postgres dollar-quoted bodies ($tag$...$tag$), so
// function/trigger definitions survive intact. Comments are dropped.
//
// It also keeps a BEGIN … END body together: in a CREATE [OR REPLACE | OR
// ALTER] [TEMP | TEMPORARY] [DEFINER = user] TRIGGER, PROCEDURE (PROC) or
// FUNCTION statement, ';' does not split while a BEGIN (or CASE) is open. END
// closes one, except END IF / END LOOP / END WHILE / END REPEAT, which close
// constructs that never opened a level. The CASE of END CASE (only whitespace
// or comments between the two) opens none, and neither does a BEGIN that is a
// statement of its own: BEGIN TRAN, TRANSACTION, DISTRIBUTED or WORK, and SQL
// Server's BEGIN DIALOG and BEGIN CONVERSATION. body is the index of the first
// statement that creates a trigger, procedure or function whose body the split
// may misread, or -1: a BEGIN … END body, or a T-SQL AS body (an AS outside
// parentheses followed, comments aside, by anything but a string or a dollar
// quote). A dollar-quoted or single-quoted body (E'…' included), or none (a
// Postgres trigger's EXECUTE FUNCTION), is read exactly. Inside a Postgres
// escape string (E'…' or e'…') a backslash escapes the next character; other
// strings escape a quote only by doubling it.
func splitPlain(sql string) (stmts []string, body int) {
	return split(sql, true)
}

// splitFlat splits SQL on every top-level ';' outside strings, quoted
// identifiers, comments and dollar-quoted bodies, with no BEGIN … END
// tracking, so it does not depend on reading a body's end correctly. A body
// comes back in pieces; the checks that run over it look only for statements
// no body can hold.
func splitFlat(sql string) []string {
	stmts, _ := split(sql, false)
	return stmts
}

// split is splitPlain, with BEGIN … END tracking only when blocks is set.
func split(sql string, blocks bool) (stmts []string, body int) {
	var b strings.Builder
	var st stmtState
	body = -1
	r := []rune(sql)
	n := len(r)

	flush := func() {
		if s := strings.TrimSpace(b.String()); s != "" {
			stmts = append(stmts, s)
			if st.misread && body < 0 {
				body = len(stmts) - 1
			}
		}
		b.Reset()
		st.reset()
	}

	for i := 0; i < n; {
		c := r[i]
		switch {
		case c == '-' && i+1 < n && r[i+1] == '-':
			i = scanLineComment(r, i)
		case isWordRune(c) && (i == 0 || !isWordRune(r[i-1])):
			j := i
			for j < n && isWordRune(r[j]) {
				j++
			}
			b.WriteString(string(r[i:j]))
			st.word(strings.ToLower(string(r[i:j])), r, j, blocks)
			i = j
		case c == '/' && i+1 < n && r[i+1] == '*':
			i = scanBlockComment(r, i)
			b.WriteRune(' ') // keep a token boundary where the comment was
		case c == '\'':
			st.afterEnd = false
			i = scanString(r, i, &b)
		case c == '"' || c == '`' || c == '[':
			st.afterEnd = false
			i = scanQuotedIdent(r, i, &b)
		case c == '$':
			st.afterEnd = false
			if tag, ok := dollarTag(r, i); ok {
				i = scanDollarQuoted(r, i, tag, &b)
			} else {
				b.WriteRune(c)
				i++
			}
		case c == ';' && st.depth > 0:
			b.WriteRune(c)
			st.afterEnd = false
			i++
		case c == ';':
			i++
			flush()
		default:
			switch c {
			case '(':
				st.parens++
			case ')':
				st.parens--
			}
			b.WriteRune(c)
			st.afterEnd = st.afterEnd && (c == ' ' || c == '\t' || c == '\n' || c == '\r')
			i++
		}
	}
	flush()
	return stmts, body
}

// stmtState is split's per-statement state: the parse of a CREATE prefix and,
// in a statement that creates a trigger, procedure or function, the tracking of
// its BEGIN … END body.
type stmtState struct {
	words     int         // words seen in the statement
	kind      createState // where the CREATE prefix parse is
	blockBody bool        // the statement creates a trigger, procedure or function
	depth     int         // open BEGIN/CASE levels inside such a body
	afterEnd  bool        // the last token was END (comments and whitespace aside)
	prev      string      // the previous word of the statement
	misread   bool        // the statement's body is one the split may misread
	parens    int         // open parentheses in the statement
}

// reset starts a new statement.
func (s *stmtState) reset() { *s = stmtState{} }

// word advances the state over the lowercased word w, which ends at r[i]. A
// CREATE prefix is parsed only when blocks is set.
func (s *stmtState) word(w string, r []rune, i int, blocks bool) {
	s.words++
	endCase := s.afterEnd && w == "case"
	s.afterEnd = w == "end"
	switch {
	case s.words == 1:
		if blocks && w == "create" {
			s.kind = kindStart
		}
	case s.kind != kindNone:
		s.kind, s.blockBody = createPrefix(s.kind, w, nextRune(r, i))
	case !s.blockBody:
	case w == "as" && s.depth == 0 && s.parens == 0 && s.prev != "table" && s.prev != "row":
		// AS starts the body, unless it names a transition table (REFERENCING
		// NEW TABLE AS n) or its body is quoted. An AS inside parentheses is a
		// cast or an alias, never a body.
		if !quotedBody(r, skipSpace(r, i)) {
			s.misread = true
		}
	case w == "begin":
		switch nextWord(r, i) {
		case "tran", "transaction", "distributed", "work", "dialog", "conversation":
		default:
			s.depth, s.misread = s.depth+1, true
		}
	case w == "case":
		if !endCase {
			s.depth, s.misread = s.depth+1, true
		}
	case w == "end" && s.depth > 0:
		switch nextWord(r, i) {
		case "if", "loop", "while", "repeat":
		default:
			s.depth--
		}
	}
	s.prev = w
}

// scanLineComment skips the -- comment at r[i] and returns the position of the
// line break that ends it (or len(r)).
func scanLineComment(r []rune, i int) int {
	for i < len(r) && r[i] != '\n' {
		i++
	}
	return i
}

// scanBlockComment skips the /* … */ comment at r[i] and returns the position
// after it; an unterminated comment runs past the end of r.
func scanBlockComment(r []rune, i int) int {
	i += 2
	for i+1 < len(r) && (r[i] != '*' || r[i+1] != '/') {
		i++
	}
	return i + 2
}

// scanString copies the single-quoted string at r[i] to b and returns the
// position after it. A doubled quote is part of the string, and so is a
// backslash-escaped character in a Postgres escape string (E'…').
func scanString(r []rune, i int, b *strings.Builder) int {
	n := len(r)
	escapes := escapeString(r, i)
	b.WriteRune(r[i])
	i++
	for i < n {
		b.WriteRune(r[i])
		if escapes && r[i] == '\\' && i+1 < n {
			b.WriteRune(r[i+1])
			i += 2
			continue
		}
		if r[i] == '\'' {
			if i+1 < n && r[i+1] == '\'' { // escaped ''
				b.WriteRune(r[i+1])
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return i
}

// scanQuotedIdent copies the quoted identifier at r[i] ("…", `…` or […]) to b
// and returns the position after it.
func scanQuotedIdent(r []rune, i int, b *strings.Builder) int {
	closer := r[i]
	if closer == '[' {
		closer = ']'
	}
	b.WriteRune(r[i])
	i++
	for i < len(r) {
		b.WriteRune(r[i])
		i++
		if r[i-1] == closer {
			break
		}
	}
	return i
}

// scanDollarQuoted copies the dollar-quoted body opened by tag at r[i] to b,
// through its closing tag, and returns the position after it.
func scanDollarQuoted(r []rune, i int, tag string, b *strings.Builder) int {
	b.WriteString(tag)
	i += len([]rune(tag))
	for i < len(r) {
		if r[i] == '$' && hasRunePrefix(r[i:], tag) {
			b.WriteString(tag)
			return i + len([]rune(tag))
		}
		b.WriteRune(r[i])
		i++
	}
	return i
}

// createState tracks the words of a CREATE statement before its object kind.
type createState int

const (
	kindNone        createState = iota // not in a CREATE prefix
	kindStart                          // after CREATE, OR REPLACE, TEMP or a DEFINER clause
	kindOr                             // after OR
	kindDefiner                        // after DEFINER, before the user
	kindDefinerHost                    // after a user name followed by '@', in the host
)

// createPrefix advances the CREATE prefix parse by the word w, followed by the
// rune next. It reports whether w is the object kind of a statement with a
// BEGIN … END body (TRIGGER, PROCEDURE, PROC, FUNCTION); any word that cannot
// continue the prefix ends it. Quoted user and host names ('u'@'h') are not
// words, so the parse stays in place over them; an unquoted host runs on over
// '.' and '-' (root@127.0.0.1, app@db-1.example.com).
func createPrefix(st createState, w string, next rune) (createState, bool) {
	switch w {
	case "trigger", "procedure", "proc", "function":
		return kindNone, st == kindStart || st == kindDefiner || st == kindDefinerHost
	}
	switch st {
	case kindStart:
		switch w {
		case "or":
			return kindOr, false
		case "temp", "temporary":
			return kindStart, false
		case "definer":
			return kindDefiner, false
		}
	case kindOr:
		if w == "replace" || w == "alter" {
			return kindStart, false
		}
	case kindDefiner:
		if next == '@' {
			return kindDefinerHost, false
		}
		return kindStart, false
	case kindDefinerHost:
		if next == '.' || next == '-' {
			return kindDefinerHost, false
		}
		return kindStart, false
	}
	return kindNone, false
}

// dollarTag reads an opening Postgres dollar-quote tag ("$$" or "$name$") at
// r[i]. As in Postgres, a '$' that continues an identifier (t$x$1) or a
// positional parameter ($1) does not open one, and a tag does not start with a
// digit.
func dollarTag(r []rune, i int) (string, bool) {
	if i > 0 && (isWordRune(r[i-1]) || r[i-1] == '$') {
		return "", false
	}
	j := i + 1
	if j < len(r) && r[j] >= '0' && r[j] <= '9' {
		return "", false
	}
	for j < len(r) && isWordRune(r[j]) {
		j++
	}
	if j < len(r) && r[j] == '$' {
		return string(r[i : j+1]), true
	}
	return "", false
}

func hasRunePrefix(r []rune, prefix string) bool {
	p := []rune(prefix)
	if len(r) < len(p) {
		return false
	}
	for i := range p {
		if r[i] != p[i] {
			return false
		}
	}
	return true
}

func isWordRune(c rune) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// nextRune returns the rune at r[i], or 0 past the end.
func nextRune(r []rune, i int) rune {
	if i < len(r) {
		return r[i]
	}
	return 0
}

// skipSpace returns the position of the first rune at or after r[i] that is
// neither whitespace nor part of a line (--) or block (/* */) comment.
func skipSpace(r []rune, i int) int {
	for i < len(r) {
		switch {
		case r[i] == ' ' || r[i] == '\t' || r[i] == '\n' || r[i] == '\r':
			i++
		case r[i] == '-' && i+1 < len(r) && r[i+1] == '-':
			for i < len(r) && r[i] != '\n' {
				i++
			}
		case r[i] == '/' && i+1 < len(r) && r[i+1] == '*':
			i += 2
			for i+1 < len(r) && (r[i] != '*' || r[i+1] != '/') {
				i++
			}
			i += 2
		default:
			return i
		}
	}
	return len(r)
}

// quotedBody reports whether a string or a dollar quote starts at r[i]: ', E'
// or e', or $.
func quotedBody(r []rune, i int) bool {
	switch nextRune(r, i) {
	case '$', '\'':
		return true
	case 'E', 'e':
		return nextRune(r, i+1) == '\''
	}
	return false
}

// escapeString reports whether the quote at r[i] opens a Postgres escape string:
// it directly follows an E or e that is a word of its own.
func escapeString(r []rune, i int) bool {
	return i > 0 && (r[i-1] == 'E' || r[i-1] == 'e') && (i == 1 || !isWordRune(r[i-2]))
}

// nextWord returns the lowercased word that follows position i in r after any
// whitespace and comments, or "" if none does.
func nextWord(r []rune, i int) string {
	i = skipSpace(r, i)
	j := i
	for j < len(r) && isWordRune(r[j]) {
		j++
	}
	return strings.ToLower(string(r[i:j]))
}
