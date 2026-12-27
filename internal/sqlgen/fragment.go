package sqlgen

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"liteorm.org/dialect"
)

// MarkerDialect renders for the dialect it wraps, but leaves every bind
// parameter a "?" marker. A subquery renders through it, and the text is then a
// fragment of the enclosing statement, whose one pass numbers every parameter in
// order. A literal '?' stays spelled "??" for that pass.
type MarkerDialect struct{ dialect.Dialect }

// AppendPlaceholder appends the marker.
func (MarkerDialect) AppendPlaceholder(b []byte, _ int) []byte { return append(b, '?') }

// RenderMarkers renders text, a whole statement whose parameters are "?" markers,
// for d, as a raw fragment of a built statement is rendered, and returns it with
// the arguments to bind. args are its arguments: a number of markers other than
// theirs is an error, unless one is a sql.NamedArg, which the statement names
// itself.
func RenderMarkers(d dialect.Dialect, text string, args []any) (string, []any, error) {
	n := 1
	expanded, bound := ExpandLists(d, text, args)
	b := appendFragment(make([]byte, 0, len(text)+2*len(args)), d, expanded, &n)
	if n-1 != len(bound) && !hasNamedArg(args) {
		// Expanding a list adds as many markers as arguments.
		return "", nil, fmt.Errorf("liteorm: the SQL has %d ? markers for %d arguments (a ? that is an operator is written ??)", n-1-len(bound)+len(args), len(args))
	}
	return finish(b, bound)
}

// ErrFewMarkers is the error, a detail to wrap, of an expression with an argument to write
// into the text and no marker for it.
var ErrFewMarkers = errors.New("fewer ? markers than arguments")

// NameArgs returns e with some of its arguments written into the text in place of their
// markers, and the others left to bind. name returns the text for an argument, or "" for
// one that is bound.
func NameArgs(d dialect.Dialect, e Expr, name func(arg any) (string, error)) (Expr, error) {
	var texts []string // by argument
	left := 0
	for i, a := range e.Args {
		text, err := name(a)
		if err != nil {
			return e, err
		}
		if text == "" {
			continue
		}
		if texts == nil {
			texts = make([]string, len(e.Args))
		}
		texts[i] = text
		left++
	}
	if left == 0 {
		return e, nil
	}
	bound := make([]any, 0, len(e.Args)-left)
	for i, a := range e.Args {
		if texts[i] == "" {
			bound = append(bound, a)
		}
	}
	n := 0
	text := appendSQL(nil, MarkerDialect{d}, e.SQL, func(b []byte) []byte {
		at := argIndex(e.Args, n)
		n++
		if at < 0 || texts[at] == "" {
			return append(b, '?')
		}
		left--
		return append(b, texts[at]...)
	})
	if left > 0 {
		return e, ErrFewMarkers
	}
	e.SQL, e.Args = string(text), bound
	return e, nil
}

// CastArgs returns e with the marker of each argument for which as returns a type written as
// a CAST of it to that type.
func CastArgs(d dialect.Dialect, e Expr, as func(arg any) string) Expr {
	if !slices.ContainsFunc(e.Args, func(a any) bool { return as(a) != "" }) {
		return e
	}
	n := 0
	e.SQL = string(appendSQL(nil, MarkerDialect{d}, e.SQL, func(b []byte) []byte {
		at := argIndex(e.Args, n)
		n++
		if at >= 0 {
			if typ := as(e.Args[at]); typ != "" {
				return append(b, "CAST(? AS "+typ+")"...)
			}
		}
		return append(b, '?')
	}))
	return e
}

func hasNamedArg(args []any) bool {
	for _, a := range args {
		if _, ok := a.(sql.NamedArg); ok {
			return true
		}
	}
	return false
}

// appendTo appends the fragment to b and its arguments to args.
func (e Expr) appendTo(b []byte, args []any, d dialect.Dialect, n *int) ([]byte, []any) {
	if e.Raw {
		e.SQL, e.Args = ExpandLists(d, e.SQL, e.Args)
		e.SQL = CloseComment(d, e.SQL)
	}
	return appendFragment(b, d, e.SQL, n), append(args, e.Args...)
}

// CloseComment returns text so that SQL can follow it: with a line break at its end
// when its last line holds what may start a comment to the end of the line. One more
// line break after a "--" that starts none, in a string say, changes nothing.
func CloseComment(d dialect.Dialect, text string) string {
	last := text[strings.LastIndexByte(text, '\n')+1:]
	if strings.Contains(last, "--") || d.Features().Has(dialect.FeatHashComment) && strings.Contains(last, "#") {
		return text + "\n"
	}
	return text
}

// appendFragment copies raw SQL into b, rewriting each '?' marker to the dialect
// placeholder for parameter *n (1-based) and advancing *n. "??" is not a marker:
// it writes one '?', which spells an operator. A '?' in a string literal, a quoted
// identifier or a comment is part of it and is copied as it is.
func appendFragment(b []byte, d dialect.Dialect, frag string, n *int) []byte {
	return appendSQL(b, d, frag, func(b []byte) []byte {
		b = d.AppendPlaceholder(b, *n)
		*n++
		return b
	})
}

// appendTexts copies raw SQL that has no parameters into b, the texts separated by
// commas. "??" writes one '?' as in a fragment, and so does '?', which can only be
// an operator here.
func appendTexts(b []byte, d dialect.Dialect, texts []string) []byte {
	for i, t := range texts {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = appendSQL(b, d, CloseComment(d, t), func(b []byte) []byte { return appendQuestionMark(b, d) })
	}
	return b
}

// appendQuestionMark appends a literal '?' of the SQL text.
func appendQuestionMark(b []byte, d dialect.Dialect) []byte {
	if _, ok := d.(MarkerDialect); ok {
		b = append(b, '?')
	}
	return append(b, '?')
}

// appendSQL copies text into b, calling mark for each '?' that stands alone in the
// code, outside literals, quoted identifiers and comments.
func appendSQL(b []byte, d dialect.Dialect, text string, mark func([]byte) []byte) []byte {
	if strings.IndexByte(text, '?') < 0 {
		return append(b, text...)
	}
	feats := d.Features()
	from := 0 // text[from:i] is still to be copied
	for i := 0; i < len(text); {
		if text[i] != '?' {
			i += max(OpaqueLen(text, i, feats), 1)
			continue
		}
		b = append(b, text[from:i]...)
		i++
		if i < len(text) && text[i] == '?' {
			i++
			b = appendQuestionMark(b, d)
		} else {
			b = mark(b)
		}
		from = i
	}
	return append(b, text[from:]...)
}

// Blank reports whether text holds no statement: nothing but white space, semicolons and
// comments, as a dialect with features feats reads them.
func Blank(text string, feats dialect.Feature) bool {
	for i := 0; i < len(text); {
		switch text[i] {
		case ' ', '\t', '\n', '\f', '\r', ';':
			i++
		case '-', '/', '#':
			n := commentLen(text[i:], feats)
			if n == 0 {
				return false
			}
			i += n
		default:
			return false
		}
	}
	return true
}

// OpaqueLen returns the length of the comment, string literal, quoted
// identifier or dollar-quoted string that starts at text[i], or 0 when none
// does, read as a dialect with features feats reads it: the comments of
// FeatHashComment and FeatNestedComment, no comment where FeatExecutableComment
// or FeatMariaDBExecutableComment make it SQL the server runs, '[' quoting
// under FeatBracketQuote, and a backslash escape under FeatBackslashEscapes. A
// quote that is never closed starts nothing. A '?' inside what it skips is
// text, not a marker; the query codegen counts parameters with it too.
func OpaqueLen(text string, i int, feats dialect.Feature) int {
	switch text[i] {
	case '-', '/', '#':
		return commentLen(text[i:], feats)
	case '\'', '"', '`', '[':
		return quotedLen(text, i, feats)
	case '$':
		return dollarQuotedLen(text, i)
	}
	return 0
}

// StripComments returns expr, an expression, without its comments, read as OpaqueLen reads
// them: a space stands for each, as in SQL. An expression that is a comment alone stays.
func StripComments(expr string, feats dialect.Feature) string {
	var b strings.Builder
	from := 0 // expr[from:] is still to be copied
	for i := 0; i < len(expr); {
		n := OpaqueLen(expr, i, feats)
		if n > 0 && strings.IndexByte("-/#", expr[i]) >= 0 {
			b.WriteString(expr[from:i])
			b.WriteByte(' ')
			from = i + n
		}
		i += max(1, n)
	}
	if from == 0 {
		return expr
	}
	b.WriteString(expr[from:])
	if out := strings.TrimSpace(b.String()); out != "" {
		return out
	}
	return expr
}

// commentLen returns the length of the comment s starts with, 0 when it starts
// with none: from -- (under FeatHashComment also from #, but from -- only before
// whitespace) to the end of the line, or from
// /* to */, counting nested ones under FeatNestedComment. A comment left open runs
// to the end of s. One whose text the server runs is no comment.
func commentLen(s string, feats dialect.Feature) int {
	hash := feats.Has(dialect.FeatHashComment)
	switch {
	case hash && len(s) > 2 && s[0] == '-' && s[2] > ' ':
		return 0
	case strings.HasPrefix(s, "--"), s[0] == '#' && hash:
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return i + 1
		}
		return len(s)
	case !strings.HasPrefix(s, "/*"),
		feats.Has(dialect.FeatExecutableComment) && strings.HasPrefix(s, "/*!"),
		feats.Has(dialect.FeatMariaDBExecutableComment) && strings.HasPrefix(s, "/*M!"):
		return 0
	}
	depth := 1
	for i := 2; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "*/"):
			i++
			if depth--; depth == 0 {
				return i + 1
			}
		case feats.Has(dialect.FeatNestedComment) && strings.HasPrefix(s[i:], "/*"):
			i++
			depth++
		}
	}
	return len(s)
}

// quotedLen returns the length of the string literal or quoted identifier that
// starts at frag[i], its quotes included, or 0 when none does. The closing quote
// written twice stands for itself. A backslash also escapes the character after
// it in a Postgres escape string, E'…', and, under FeatBackslashEscapes, in
// every '…' or "…" string. A quote that is never closed starts nothing. '['
// opens an identifier only under FeatBracketQuote.
func quotedLen(frag string, i int, feats dialect.Feature) int {
	closeCh := frag[i]
	if closeCh == '[' {
		if !feats.Has(dialect.FeatBracketQuote) {
			return 0
		}
		closeCh = ']'
	}
	escapes := closeCh == '\'' && escapeString(frag[:i]) ||
		(closeCh == '\'' || closeCh == '"') && feats.Has(dialect.FeatBackslashEscapes)
	for j := i + 1; j < len(frag); j++ {
		switch {
		case escapes && frag[j] == '\\':
			j++
		case frag[j] != closeCh:
		case j+1 < len(frag) && frag[j+1] == closeCh:
			j++
		default:
			return j + 1 - i
		}
	}
	return 0
}

// escapeString reports whether a string literal after before is an escape
// string: before ends in an E that is a word of its own.
func escapeString(before string) bool {
	n := len(before)
	if n == 0 || before[n-1]|0x20 != 'e' {
		return false
	}
	return n == 1 || !wordByte(before[n-2])
}

// dollarQuotedLen returns the length of the Postgres dollar-quoted string, $$…$$
// or $tag$…$tag$, that starts at frag[i], or 0 when none does. A '$' that goes on
// a word or starts a numbered parameter opens none, and neither does a tag that
// is not repeated.
func dollarQuotedLen(frag string, i int) int {
	if i > 0 && wordByte(frag[i-1]) {
		return 0
	}
	end := i + 1
	for end < len(frag) && frag[end] != '$' && wordByte(frag[end]) {
		end++
	}
	if end == len(frag) || frag[end] != '$' || frag[i+1] >= '0' && frag[i+1] <= '9' {
		return 0
	}
	tag := frag[i : end+1]
	if j := strings.Index(frag[end+1:], tag); j >= 0 {
		return len(tag) + j + len(tag)
	}
	return 0
}

// wordByte reports whether c can be part of an unquoted SQL word.
func wordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}
