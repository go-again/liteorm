package migrate

import (
	"errors"
	"strings"

	"liteorm.org/dialect"
)

// statement is one statement of a step: sql is what runs, and checks are the
// statements the refusal checks look at, without their comments: sql itself,
// or for a goose StatementBegin … StatementEnd block or a GO batch, the
// statements inside it.
//
// checks[body:] start at the block's first CREATE TRIGGER, PROCEDURE or
// FUNCTION with a body the splitter may misread (see split). That body may
// hold transaction control that runs only when the object fires or is called,
// and a block is often marked because the splitter would misread where the
// body ends, so the transaction-control checks skip those statements. body is
// len(checks) when there is no such statement.
type statement struct {
	sql    string
	checks []string
	body   int
}

// syntax is the dialect-specific part of how the splitter reads SQL, from the
// dialect's lexing feature flags. The zero value reads none of it: no '#'
// comments, no executable comments, no nested comments, no bracket-quoted
// identifiers, no GO batches and no backslash escapes outside E'…'.
type syntax struct {
	hashComments   bool // '#' starts a line comment, and '--' mostly before whitespace only (FeatHashComment)
	execComments   bool // /*! … */ is SQL the server runs (FeatExecutableComment)
	mariaDBExec    bool // /*M! … */ is SQL the server runs (FeatMariaDBExecutableComment)
	nestedComments bool // block comments nest (FeatNestedComment)
	brackets       bool // [name] quotes an identifier (FeatBracketQuote)
	batches        bool // a line holding only GO ends a batch (FeatBatchSeparator)
	backslashes    bool // a backslash escapes the next character of a '…' or "…" string (FeatBackslashEscapes)
}

// syntaxOf returns the syntax of a dialect with features f.
func syntaxOf(f dialect.Feature) syntax {
	return syntax{
		hashComments:   f.Has(dialect.FeatHashComment),
		execComments:   f.Has(dialect.FeatExecutableComment),
		mariaDBExec:    f.Has(dialect.FeatMariaDBExecutableComment),
		nestedComments: f.Has(dialect.FeatNestedComment),
		brackets:       f.Has(dialect.FeatBracketQuote),
		batches:        f.Has(dialect.FeatBatchSeparator),
		backslashes:    f.Has(dialect.FeatBackslashEscapes),
	}
}

var (
	errNoStatementEnd    = errors.New("a StatementBegin marker has no matching StatementEnd")
	errStrayStatementEnd = errors.New("a StatementEnd marker has no matching StatementBegin")
)

// splitStatements returns the statements of a migration body as they run (see
// parseStatements). A body with unmatched statement markers, which checkStep
// refuses before any step runs, yields the statements read so far.
func splitStatements(sql string, syn syntax) []string {
	stmts, _ := parseStatements(sql, syn)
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
// reverse) is an error.
//
// With GO batches (syn.batches), the text outside such blocks that holds a GO
// line is split into batches at those lines instead, and each batch runs whole,
// as the database's own tools run a script: a T-SQL procedure body or a
// variable declared earlier in the batch stays together. The refusal checks see
// each statement of the batch. A GO line is read only outside strings, quoted
// identifiers and comments. The rest of the body is split by split.
func parseStatements(sql string, syn syntax) ([]statement, error) {
	var out []statement
	var lines []string
	inBlock := false
	group := func(text string, subs []piece, body int) {
		if len(subs) == 0 {
			return
		}
		if body < 0 {
			body = len(subs)
		}
		out = append(out, statement{sql: text, checks: bares(subs), body: body})
	}
	flush := func() {
		text := strings.Join(lines, "\n")
		lines = lines[:0]
		subs, body, seps := split(text, true, syn)
		switch {
		case inBlock:
			group(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), ";")), subs, body)
		case len(seps) > 0:
			for _, batch := range cutBatches(text, seps) {
				subs, body, _ := split(batch, true, syn)
				group(strings.TrimSpace(batch), subs, body)
			}
		default:
			for _, s := range subs {
				out = append(out, statement{sql: s.sql, checks: []string{s.bare}, body: 1})
			}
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

// cutBatches cuts text into the batches between the GO lines seps (rune
// offsets, in order) that split found.
func cutBatches(text string, seps []span) []string {
	r := []rune(text)
	var out []string
	at := 0
	for _, s := range seps {
		out = append(out, string(r[at:s.start]))
		at = s.end
	}
	return append(out, string(r[at:]))
}

// bares returns the comment-free text of each piece.
func bares(ps []piece) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.bare
	}
	return out
}

// piece is one statement split found: sql is its text as it runs, from its
// first token to its last, with the block comments inside it, so an optimizer
// hint (/*+ … */) or an executable comment reaches the server, and
// without its line comments, which no server needs (and MySQL reads only when
// a space follows the --); bare is the same statement with every comment
// replaced by a space (an executable comment by the SQL it holds), the form
// the refusal checks read.
type piece struct {
	sql, bare string
}

// span is a range of rune offsets [start, end).
type span struct{ start, end int }

// splitFlat splits SQL on every top-level ';' (and GO line) outside strings,
// quoted identifiers, comments and dollar-quoted bodies, with no BEGIN … END
// tracking, so it does not depend on reading a body's end correctly. A body
// comes back in pieces; the checks that run over it look only for statements
// no body can hold.
func splitFlat(sql string, syn syntax) []piece {
	stmts, _, _ := split(sql, false, syn)
	return stmts
}

// split splits SQL into statements on top-level ';'. It is quote- and
// comment-aware: it ignores ';' inside single-quoted strings (and "…" strings
// with syn.backslashes), quoted identifiers ("..." / `...`, and [...] with
// syn.brackets), line (`--`, and
// '#' with syn.hashComments) and block (`/* */`, nested with
// syn.nestedComments) comments, and Postgres dollar-quoted bodies
// ($tag$...$tag$), so function/trigger definitions survive intact. A statement
// keeps the block comments inside it; its line comments, and comments before
// its first token or after its last, are dropped, and a statement that is only
// comments is none, apart from an executable comment (/*! … */ with
// syn.execComments, /*M! … */ with syn.mariaDBExec), which is SQL.
// With syn.batches, a line holding only GO (in any case, outside strings and
// comments) also ends a statement; seps lists those lines, each from the start
// of its line to its line break (or the end of sql).
//
// With blocks set, it also keeps a BEGIN … END body together: in a CREATE [OR
// REPLACE | OR ALTER] [TEMP | TEMPORARY] [DEFINER = user] TRIGGER, PROCEDURE
// (PROC) or FUNCTION statement, ';' does not split while a BEGIN (or CASE) is open. END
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
// escape string (E'…' or e'…') a backslash escapes the next character, and so
// it does in every '…' and "…" string with syn.backslashes (MySQL without
// NO_BACKSLASH_ESCAPES, where "…" is a string, not an identifier); other
// strings escape a quote only by doubling it.
func split(sql string, blocks bool, syn syntax) (stmts []piece, body int, seps []span) {
	var b, run strings.Builder // the statement's bare and run text
	var st stmtState
	body = -1
	r := []rune(sql)
	n := len(r)
	first, last := -1, 0 // the run text from the statement's first token to its last

	flush := func() {
		if first >= 0 {
			stmts = append(stmts, piece{sql: run.String()[first:last], bare: strings.TrimSpace(b.String())})
			if st.misread && body < 0 {
				body = len(stmts) - 1
			}
		}
		b.Reset()
		run.Reset()
		st.reset()
		first = -1
	}

	for i := 0; i < n; {
		c := r[i]
		if syn.batches && (i == 0 || r[i-1] == '\n') {
			if end := goLine(r, i); end >= 0 {
				flush()
				seps = append(seps, span{i, end})
				i = end
				continue
			}
		}
		from := i
		token := true // r[from:i] is a token of the statement, not space or a comment
		switch {
		case startsLineComment(r, i, syn):
			i = scanLineComment(r, i)
			continue // a line comment is left out of the run text too
		case isWordRune(c) && (i == 0 || !isWordRune(r[i-1])):
			j := i
			for j < n && isWordRune(r[j]) {
				j++
			}
			b.WriteString(string(r[i:j]))
			st.word(strings.ToLower(string(r[i:j])), r, j, blocks, syn)
			i = j
		case c == '/' && i+1 < n && r[i+1] == '*':
			i = scanBlockComment(r, i, syn)
			if inner, ok := executableComment(r[from:i], syn); ok {
				b.WriteString(" " + inner + " ")
				st.afterEnd = false
			} else {
				b.WriteRune(' ') // keep a token boundary where the comment was
				token = false
			}
		case c == '\'', c == '"' && syn.backslashes:
			st.afterEnd = false
			i = scanString(r, i, c == '\'' && escapeString(r, i) || syn.backslashes, &b)
		case c == '"' || c == '`' || c == '[' && syn.brackets:
			st.afterEnd = false
			i = scanQuotedIdent(r, i, &b)
		case c == '$':
			st.afterEnd = false
			if n := dollarTag(r, i); n > 0 {
				i = scanDollarQuoted(r, i, string(r[i:i+n]), &b)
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
			continue
		default:
			switch c {
			case '(':
				st.parens++
			case ')':
				st.parens--
			}
			b.WriteRune(c)
			st.afterEnd = st.afterEnd && isSpace(c)
			i++
			token = !isSpace(c)
		}
		if token && first < 0 {
			first = run.Len()
		}
		run.WriteString(string(r[from:i]))
		if token {
			last = run.Len()
		}
	}
	flush()
	return stmts, body, seps
}

// goLine returns the position of the line break that ends the line starting
// at r[i] when that line holds only GO, in any case, with spaces or tabs around
// it (and a carriage return before the break); else -1.
func goLine(r []rune, i int) int {
	for i < len(r) && (r[i] == ' ' || r[i] == '\t') {
		i++
	}
	if i+1 >= len(r) || r[i] != 'g' && r[i] != 'G' || r[i+1] != 'o' && r[i+1] != 'O' {
		return -1
	}
	for i += 2; i < len(r) && r[i] != '\n'; i++ {
		if !isSpace(r[i]) {
			return -1
		}
	}
	return i
}

// executableComment reports whether the block comment c is an executable comment
// (/*! … */ with syn.execComments, /*M! … */ with syn.mariaDBExec; the M is a
// capital), and returns the SQL it holds: the text after the '!' and the optional
// server version, before the closing */.
func executableComment(c []rune, syn syntax) (string, bool) {
	var inner []rune
	switch {
	case syn.execComments && hasRunePrefix(c, "/*!"):
		inner = c[len("/*!"):]
	case syn.mariaDBExec && hasRunePrefix(c, "/*M!"):
		inner = c[len("/*M!"):]
	default:
		return "", false
	}
	if len(inner) >= 2 && inner[len(inner)-2] == '*' && inner[len(inner)-1] == '/' {
		inner = inner[:len(inner)-2]
	}
	for len(inner) > 0 && inner[0] >= '0' && inner[0] <= '9' {
		inner = inner[1:]
	}
	return string(inner), true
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

// word advances the state over the lowercased word w, which ends at r[i], read
// with syntax syn. A CREATE prefix is parsed only when blocks is set.
func (s *stmtState) word(w string, r []rune, i int, blocks bool, syn syntax) {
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
		if !quotedBody(r, skipSpace(r, i, syn)) {
			s.misread = true
		}
	case w == "begin":
		switch nextWord(r, i, syn) {
		case "tran", "transaction", "distributed", "work", "dialog", "conversation":
		default:
			s.depth, s.misread = s.depth+1, true
		}
	case w == "case":
		if !endCase {
			s.depth, s.misread = s.depth+1, true
		}
	case w == "end" && s.depth > 0:
		switch nextWord(r, i, syn) {
		case "if", "loop", "while", "repeat":
		default:
			s.depth--
		}
	}
	s.prev = w
}

// startsLineComment reports whether a line comment starts at r[i]: --, or # with
// syn.hashComments. MySQL, whose syntax that is, takes -- for a comment only before
// whitespace, so that x--1 is x - -1, and a statement cut there would run without its
// WHERE. Many files have comments without the space all the same, so there a -- before
// anything else is SQL only right after an operand, or between one and what looks like a
// number, a variable or an expression in parentheses.
func startsLineComment(r []rune, i int, syn syntax) bool {
	if r[i] == '#' {
		return syn.hashComments
	}
	if r[i] != '-' || nextRune(r, i+1) != '-' {
		return false
	}
	next := nextRune(r, i+2)
	if !syn.hashComments || next <= ' ' {
		return true
	}
	j := i - 1
	for j >= 0 && (r[j] == ' ' || r[j] == '\t') {
		j--
	}
	if j < 0 || strings.ContainsRune("\r\n,(;", r[j]) {
		return true
	}
	return j < i-1 && (next < '0' || next > '9') && !strings.ContainsRune(".(@", next)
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
// after it, or len(r) for an unterminated comment. With syn.nestedComments a
// /* inside the comment opens a nested one that its own */ closes.
func scanBlockComment(r []rune, i int, syn syntax) int {
	depth := 0
	for i+1 < len(r) {
		switch {
		case r[i] == '/' && r[i+1] == '*' && (depth == 0 || syn.nestedComments):
			depth++
			i += 2
		case r[i] == '*' && r[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(r)
}

// scanString copies the string at r[i], quoted with the quote r[i] is, to b and
// returns the position after it. A doubled quote is part of the string, and
// with escapes so is a backslash and the character after it.
func scanString(r []rune, i int, escapes bool, b *strings.Builder) int {
	n := len(r)
	quote := r[i]
	b.WriteRune(quote)
	i++
	for i < n {
		b.WriteRune(r[i])
		if escapes && r[i] == '\\' && i+1 < n {
			b.WriteRune(r[i+1])
			i += 2
			continue
		}
		if r[i] == quote {
			if i+1 < n && r[i+1] == quote { // a doubled quote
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
// and returns the position after it. The closing quote written twice stands for itself.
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
		if r[i-1] != closer {
			continue
		}
		if i == len(r) || r[i] != closer {
			break
		}
		b.WriteRune(r[i])
		i++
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

// nextRune returns the rune at r[i], or 0 past the end.
func nextRune(r []rune, i int) rune {
	if i < len(r) {
		return r[i]
	}
	return 0
}

// skipSpace returns the position of the first rune at or after r[i] that is
// neither whitespace nor part of a line (--, or # with syn.hashComments) or
// block (/* */) comment, read with syntax syn.
func skipSpace(r []rune, i int, syn syntax) int {
	for i < len(r) {
		switch {
		case isSpace(r[i]):
			i++
		case startsLineComment(r, i, syn):
			i = scanLineComment(r, i)
		case r[i] == '/' && i+1 < len(r) && r[i+1] == '*':
			i = scanBlockComment(r, i, syn)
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
func nextWord(r []rune, i int, syn syntax) string {
	i = skipSpace(r, i, syn)
	j := i
	for j < len(r) && isWordRune(r[j]) {
		j++
	}
	return strings.ToLower(string(r[i:j]))
}
