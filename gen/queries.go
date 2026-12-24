package gen

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"liteorm.org/dialect"
)

// This file is the SQL→typed-Go codegen mode (the schema→models mode lives in
// gen.go). It parses the sqlc annotation grammar — `-- name: Name :cmd` — so
// existing sqlc query files parse unchanged, and emits typed Go functions over
// liteorm's runtime: :one/:many become query.Raw-backed readers, the :exec*
// family become ExecContext wrappers.
//
// This mode does not parse SQL, so result and argument Go types are supplied by
// lightweight companion directives:
//
//	-- name: GetUser :one
//	-- liteorm:result User
//	-- liteorm:arg id int64
//	SELECT id, name FROM users WHERE id = ?;
//
// Result/arg types are emitted verbatim, so they must be valid in the generated
// package (a local type like User, a builtin like int64, or time.Time, which the
// generated file imports when used). The :exec family needs no result
// directive. Without -- liteorm:arg directives, the arguments are named arg1,
// arg2, … and typed any, one per bind parameter: the highest $N, or else the
// number of ? markers, outside strings, quoted identifiers and comments. A
// backslash escapes a quote only in an E'…' string, unless [WithDialectFeatures]
// gives dialect.FeatBackslashEscapes, as MySQL SQL needs.
// Argument names are made unique in the generated function (see [EmitQuery]).
// SQL that a raw string cannot hold, such as MySQL's backtick-quoted
// identifiers, is emitted as an interpreted string literal.

// QueryCmd is the sqlc command verb after the colon.
type QueryCmd string

const (
	CmdOne        QueryCmd = "one"        // returns (T, error); ErrNoRows when empty
	CmdMany       QueryCmd = "many"       // returns ([]T, error)
	CmdExec       QueryCmd = "exec"       // returns error
	CmdExecRows   QueryCmd = "execrows"   // returns (int64 affected, error)
	CmdExecResult QueryCmd = "execresult" // returns (liteorm.Result, error)
	CmdExecLastID QueryCmd = "execlastid" // returns (int64 last-insert-id, error)
)

// valid reports whether c is one of the commands above.
func (c QueryCmd) valid() bool {
	switch c {
	case CmdOne, CmdMany, CmdExec, CmdExecRows, CmdExecResult, CmdExecLastID:
		return true
	}
	return false
}

// QueryArg is one positional parameter of a query.
type QueryArg struct {
	Name string
	Type string
}

// Query is a single parsed annotated statement.
type Query struct {
	Name   string
	Cmd    QueryCmd
	SQL    string
	Result string // Go result type for :one/:many
	Args   []QueryArg
}

var (
	nameRe   = regexp.MustCompile(`^--\s*name:\s*(\w+)\s+:(\w+)\s*$`)
	resultRe = regexp.MustCompile(`^--\s*liteorm:result\s+(.+?)\s*$`)
	argRe    = regexp.MustCompile(`^--\s*liteorm:arg\s+(\w+)(?:\s+(.+?))?\s*$`)
)

// ParseOption sets how [ParseQueries] reads SQL.
type ParseOption func(*parseConfig)

// parseConfig is what the ParseOptions set.
type parseConfig struct {
	features dialect.Feature // the lexing features of the backend the SQL is for
}

// WithDialectFeatures reads the SQL as the backend with features f lexes it,
// where that changes the arguments a query has. With
// dialect.FeatBackslashEscapes (MySQL and MariaDB, unless the session's
// sql_mode has NO_BACKSLASH_ESCAPES) a backslash escapes the next character of
// a '…' or "…" string, so the ? in 'it\'s ?' is no marker. Without it a
// backslash is an ordinary character there, as on SQLite. With an opened
// session, pass sess.Dialect().Features().
func WithDialectFeatures(f dialect.Feature) ParseOption {
	return func(c *parseConfig) { c.features = f }
}

// ParseQueries parses sqlc-annotated SQL into Query values, in source order.
// The SQL is read without backslash escapes unless [WithDialectFeatures] says
// the backend has them.
func ParseQueries(src string, opts ...ParseOption) ([]Query, error) {
	var cfg parseConfig
	for _, o := range opts {
		o(&cfg)
	}
	var out []Query
	var cur *Query
	var body []string

	flush := func() error {
		if cur == nil {
			return nil
		}
		cur.SQL = strings.TrimRight(strings.TrimSpace(strings.Join(body, "\n")), ";")
		if err := finalize(cur, cfg); err != nil {
			return err
		}
		out = append(out, *cur)
		cur, body = nil, nil
		return nil
	}

	for line := range strings.SplitSeq(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if m := nameRe.FindStringSubmatch(trimmed); m != nil {
			if err := flush(); err != nil {
				return nil, err
			}
			cmd := QueryCmd(m[2])
			if !cmd.valid() {
				return nil, fmt.Errorf("gen: query %q has unknown command %q", m[1], m[2])
			}
			cur = &Query{Name: m[1], Cmd: cmd}
			continue
		}
		if cur == nil {
			continue // skip preamble before the first -- name: directive
		}
		if m := resultRe.FindStringSubmatch(trimmed); m != nil {
			cur.Result = m[1]
			continue
		}
		if m := argRe.FindStringSubmatch(trimmed); m != nil {
			arg := QueryArg{Name: m[1], Type: m[2]}
			if arg.Type == "" { // single token → it's the type, auto-name it
				arg.Type, arg.Name = m[1], ""
			}
			cur.Args = append(cur.Args, arg)
			continue
		}
		body = append(body, line)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// finalize validates a query and fills in argument names/types from the
// placeholder count when directives are absent.
func finalize(q *Query, cfg parseConfig) error {
	if q.SQL == "" {
		return fmt.Errorf("gen: query %q has no SQL", q.Name)
	}
	if (q.Cmd == CmdOne || q.Cmd == CmdMany) && q.Result == "" {
		return fmt.Errorf("gen: query %q (:%s) needs a `-- liteorm:result <Type>` directive", q.Name, q.Cmd)
	}
	n := placeholderCount(q.SQL, cfg.features.Has(dialect.FeatBackslashEscapes))
	for len(q.Args) < n {
		q.Args = append(q.Args, QueryArg{Type: "any"})
	}
	q.Args = q.Args[:n] // ignore surplus directives
	for i := range q.Args {
		if q.Args[i].Name == "" {
			q.Args[i].Name = fmt.Sprintf("arg%d", i+1)
		}
		if q.Args[i].Type == "" {
			q.Args[i].Type = "any"
		}
	}
	return nil
}

// placeholderCount returns the number of bind parameters: the highest $N for
// Postgres-style SQL, else the count of ? markers. Markers inside strings,
// quoted identifiers, comments and dollar-quoted bodies are not parameters. When
// $N appears, ? is not counted, as it is then the Postgres jsonb operator. With
// backslashes, strings are read with backslash escapes (see scanPlaceholders).
func placeholderCount(sql string, backslashes bool) int {
	hi, questions := scanPlaceholders(sql, backslashes)
	if hi > 0 {
		return hi
	}
	return questions
}

// scanPlaceholders walks sql outside quoted text and comments, returning the
// highest $N parameter and the number of ? markers. It reads quotes and
// comments the way the migration splitter does: '…' strings end at a quote that
// is not doubled, and in a Postgres escape string (E'…') a backslash also
// escapes a quote; "…" and `…` are quoted identifiers; -- and /* … */ are
// comments; $tag$ … $tag$ is a dollar-quoted body. A […] identifier (SQLite,
// SQL Server) hides a ?, but not a $N, which is a Postgres array subscript there.
// With backslashes (MySQL's backslash escapes), a backslash escapes the next
// character of every '…' string, and "…" is a string read the same way.
func scanPlaceholders(sql string, backslashes bool) (hi, questions int) {
	inBracket := false
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			i = indexFrom(sql, i, "\n")
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			i = indexFrom(sql, i+2, "*/") + 2
		case c == '\'', c == '"' && backslashes:
			escapes := backslashes || i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i == 1 || !isWordByte(sql[i-2]))
			for i++; i < len(sql); i++ {
				if escapes && sql[i] == '\\' {
					i++
					continue
				}
				if sql[i] == c {
					if i+1 < len(sql) && sql[i+1] == c {
						i++
						continue
					}
					break
				}
			}
			i++
		case c == '"' || c == '`':
			i = indexFrom(sql, i+1, string(c)) + 1
		case c == '[':
			inBracket = true
			i++
		case c == ']':
			inBracket = false
			i++
		case c == '?':
			if !inBracket {
				questions++
			}
			i++
		case c == '$':
			if i > 0 && (isWordByte(sql[i-1]) || sql[i-1] == '$') {
				i++ // continues an identifier (t$1) or a tag
				continue
			}
			j := i + 1
			for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}
			if j > i+1 {
				if n, err := strconv.Atoi(sql[i+1 : j]); err == nil {
					hi = max(hi, n)
				}
				i = j
				continue
			}
			for j < len(sql) && isWordByte(sql[j]) {
				j++
			}
			if j < len(sql) && sql[j] == '$' { // a $tag$ … $tag$ body
				tag := sql[i : j+1]
				i = indexFrom(sql, j+1, tag) + len(tag)
				continue
			}
			i++
		default:
			i++
		}
	}
	return hi, questions
}

// indexFrom returns the index of sub in s at or after i, or len(s) when absent.
func indexFrom(s string, i int, sub string) int {
	if i >= len(s) {
		return len(s)
	}
	if j := strings.Index(s[i:], sub); j >= 0 {
		return i + j
	}
	return len(s)
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// WriteQueries writes Go source for queries into package pkg: one SQL constant
// and one function per query (see [EmitQuery] for how parameters are named).
// With no queries it writes a file holding only the package clause, so a
// regenerated file whose queries were all removed still compiles.
//
// Each query declares its function, named after the query, and the constant
// <name>SQL with the first letter lower-cased (getUserSQL for GetUser). Two
// queries that would declare one name (a name repeated, GetUser and getUser,
// or a query named getUserSQL beside GetUser) are an error naming both, and so
// is a name EmitQuery rejects; nothing is written then.
func WriteQueries(w io.Writer, pkg string, queries []Query) error {
	declared := map[string]string{} // declared name → the query that declares it
	for _, q := range queries {
		if err := checkQueryName(q.Name); err != nil {
			return err
		}
		for _, name := range []string{q.Name, queryConstName(q.Name)} {
			if other, ok := declared[name]; ok {
				return fmt.Errorf("gen: queries %q and %q both declare %s", other, q.Name, name)
			}
			declared[name] = q.Name
		}
	}
	var b strings.Builder
	for _, q := range queries {
		if err := EmitQuery(&b, q); err != nil {
			return err
		}
	}
	return WriteFile(w, bannerName, pkg, ImportsFor(queries), b.String())
}
