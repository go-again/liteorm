package migrate

import (
	"errors"
	"strings"
)

// statement is one statement of a step: sql is what runs, and checks are the
// statements the refusal checks look at, which is sql itself or, for a goose
// StatementBegin … StatementEnd block, every statement inside the block.
type statement struct {
	sql    string
	checks []string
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
// run verbatim without its trailing ';'. As in goose, the markers are read line
// by line, whatever precedes them, and a StatementBegin without its
// StatementEnd (or the reverse) is an error. The rest of the body is split by
// splitPlain.
func parseStatements(sql string) ([]statement, error) {
	var out []statement
	var lines []string
	inBlock := false
	flush := func() {
		text := strings.Join(lines, "\n")
		lines = lines[:0]
		if !inBlock {
			for _, s := range splitPlain(text) {
				out = append(out, statement{sql: s, checks: []string{s}})
			}
			return
		}
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), ";"))
		if s != "" {
			out = append(out, statement{sql: s, checks: splitPlain(text)})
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
// It also keeps a BEGIN … END body together: inside a CREATE TRIGGER,
// CREATE PROCEDURE or CREATE FUNCTION statement, ';' does not split while a
// BEGIN (or CASE) is open; END closes it, except END IF / END LOOP / END WHILE /
// END REPEAT, which close constructs that never opened a level.
func splitPlain(sql string) []string {
	var stmts []string
	var b strings.Builder
	r := []rune(sql)
	n := len(r)

	// Per-statement block tracking for CREATE TRIGGER/PROCEDURE/FUNCTION bodies.
	words := 0         // words seen in the current statement
	creating := false  // the statement starts with CREATE
	blockBody := false // … and creates a trigger, procedure or function
	depth := 0         // open BEGIN/CASE levels inside such a body

	flush := func() {
		if s := strings.TrimSpace(b.String()); s != "" {
			stmts = append(stmts, s)
		}
		b.Reset()
		words, creating, blockBody, depth = 0, false, false, 0
	}

	for i := 0; i < n; {
		c := r[i]
		switch {
		case c == '-' && i+1 < n && r[i+1] == '-':
			for i < n && r[i] != '\n' {
				i++
			}
		case isWordRune(c) && (i == 0 || !isWordRune(r[i-1])):
			j := i
			for j < n && isWordRune(r[j]) {
				j++
			}
			w := strings.ToLower(string(r[i:j]))
			b.WriteString(string(r[i:j]))
			i = j
			words++
			switch {
			case words == 1:
				creating = w == "create"
			case creating && !blockBody && words <= 6 && (w == "trigger" || w == "procedure" || w == "function"):
				blockBody = true
			case blockBody && (w == "begin" || w == "case"):
				depth++
			case blockBody && w == "end" && depth > 0:
				switch nextWord(r, i) {
				case "if", "loop", "while", "repeat":
				default:
					depth--
				}
			}
		case c == '/' && i+1 < n && r[i+1] == '*':
			i += 2
			for i+1 < n && (r[i] != '*' || r[i+1] != '/') {
				i++
			}
			i += 2
			b.WriteRune(' ') // keep a token boundary where the comment was
		case c == '\'':
			b.WriteRune(c)
			i++
			for i < n {
				b.WriteRune(r[i])
				if r[i] == '\'' {
					if i+1 < n && r[i+1] == '\'' { // escaped ''
						b.WriteRune(r[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '"' || c == '`' || c == '[':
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
			if tag, ok := dollarTag(r, i); ok {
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
			i++
		case c == ';':
			i++
			flush()
		default:
			b.WriteRune(c)
			i++
		}
	}
	flush()
	return stmts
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

// nextWord returns the lowercased word that follows position i in r after any
// whitespace, or "" if none does.
func nextWord(r []rune, i int) string {
	for i < len(r) && (r[i] == ' ' || r[i] == '\t' || r[i] == '\n' || r[i] == '\r') {
		i++
	}
	j := i
	for j < len(r) && isWordRune(r[j]) {
		j++
	}
	return strings.ToLower(string(r[i:j]))
}
