package sqlgen

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"slices"
	"strings"

	"liteorm.org/dialect"
)

// ExpandLists writes out the lists of a raw fragment: a slice or array that args
// binds to the marker of IN ?, IN (?), NOT IN ? or NOT IN (?) becomes one marker
// and one argument per element, IN (?, ?, ?). An element that is a list itself is
// a row of values, (?, ?). An empty list becomes the empty set, so that IN
// matches no row and NOT IN every row. A []byte and a driver.Valuer are values,
// not lists, and an argument in any other place is left as it is, as is one a
// sql.NamedArg binds by name. text and args are returned unchanged when there is
// nothing to expand.
func ExpandLists(d dialect.Dialect, text string, args []any) (string, []any) {
	if !slices.ContainsFunc(args, func(a any) bool { _, ok := listOf(a); return ok }) {
		return text, args
	}
	var b strings.Builder
	var out []any
	from, next := 0, 0 // text[from:] and args[next:] are still to be copied
	for _, m := range listMarkers(text, d.Features()) {
		at := argIndex(args, m.n)
		if at < 0 {
			break
		}
		list, ok := listOf(args[at])
		if !ok || !m.in {
			continue
		}
		out = append(out, args[next:at]...)
		next = at + 1
		if list.Len() == 0 {
			b.WriteString(text[from:m.start])
			b.WriteString(emptySet(d, m.not))
		} else {
			b.WriteString(text[from:m.open])
			b.WriteByte('(')
			out = appendList(&b, out, list)
			b.WriteByte(')')
		}
		from = m.end
	}
	if from == 0 {
		return text, args
	}
	b.WriteString(text[from:])
	return b.String(), append(out, args[next:]...)
}

// appendList writes a marker for each element of list, separated by commas, and
// appends the elements to args.
func appendList(b *strings.Builder, args []any, list reflect.Value) []any {
	for i := range list.Len() {
		if i > 0 {
			b.WriteString(", ")
		}
		v := list.Index(i).Interface()
		row, ok := listOf(v)
		if !ok {
			b.WriteByte('?')
			args = append(args, v)
			continue
		}
		b.WriteByte('(')
		args = appendList(b, args, row)
		b.WriteByte(')')
	}
	return args
}

// emptySet is the end of a condition, from its IN or NOT IN on, that is false for
// IN and true for NOT IN whatever is to the left of it, NULL included. A database
// with arrays types the column of a subquery before it compares it, so it gets an
// empty array, which takes the type of the left side.
func emptySet(d dialect.Dialect, not bool) string {
	array := d.Features().Has(dialect.FeatArray)
	switch {
	case array && not:
		return "<> ALL ('{}')"
	case array:
		return "= ANY ('{}')"
	case not:
		return "NOT IN (SELECT NULL WHERE 1=0)"
	}
	return "IN (SELECT NULL WHERE 1=0)"
}

// MatchesAll reports whether e is nothing but a column that is NOT IN an empty
// list, which is true for every row.
func (e Expr) MatchesAll(d dialect.Dialect) bool {
	markers := listMarkers(e.SQL, d.Features())
	if !e.Raw || len(markers) != 1 || !markers[0].in || !markers[0].not {
		return false
	}
	at := argIndex(e.Args, 0)
	if at < 0 {
		return false
	}
	if list, ok := listOf(e.Args[at]); !ok || list.Len() > 0 {
		return false
	}
	left, right := strings.TrimSpace(e.SQL[:markers[0].start]), strings.TrimSpace(e.SQL[markers[0].end:])
	for strings.HasPrefix(left, "(") && strings.HasSuffix(right, ")") {
		left, right = strings.TrimSpace(left[1:]), strings.TrimSpace(right[:len(right)-1])
	}
	return right == "" && columnRef(left, d.Features())
}

// columnRef reports whether s is a column name, quoted or not, qualified or not.
func columnRef(s string, feats dialect.Feature) bool {
	for i := 0; i < len(s); {
		switch n := OpaqueLen(s, i, feats); {
		case n > 0 && s[i] != '\'' && s[i] != '-' && s[i] != '/' && s[i] != '#':
			i += n
		case wordByte(s[i]), s[i] == '.':
			i++
		default:
			return false
		}
	}
	return s != ""
}

// argIndex returns the index of the argument the marker n (0-based) binds, or -1
// when there is none. A sql.NamedArg binds to a name in the text, not to a marker.
func argIndex(args []any, n int) int {
	for i, a := range args {
		if _, named := a.(sql.NamedArg); named {
			continue
		}
		if n == 0 {
			return i
		}
		n--
	}
	return -1
}

// listOf returns v as a list when it is a slice or an array, other than one of
// bytes or one that makes a value of itself.
func listOf(v any) (reflect.Value, bool) {
	if _, ok := v.(driver.Valuer); ok || v == nil {
		return reflect.Value{}, false
	}
	rv := reflect.ValueOf(v)
	if k := rv.Kind(); k != reflect.Slice && k != reflect.Array || rv.Type().Elem().Kind() == reflect.Uint8 {
		return reflect.Value{}, false
	}
	return rv, true
}

// listMarker is a '?' marker of a fragment.
type listMarker struct {
	n   int  // its number, from 0
	in  bool // it is all there is to the right of an IN
	not bool // of a NOT IN
	// text[start:end] is the operator with its right side, IN ? or NOT IN (?), and
	// text[open:end] the right side alone.
	start, open, end int
}

// listMarkers returns the markers of text, read as a dialect with features feats
// reads it.
func listMarkers(text string, feats dialect.Feature) []listMarker {
	var out []listMarker
	toks := lex(text, feats)
	word := func(i int, w string) bool {
		return i >= 0 && toks[i].word && strings.EqualFold(text[toks[i].start:toks[i].end], w)
	}
	char := func(i int, c byte) bool {
		return i >= 0 && i < len(toks) && toks[i].end == toks[i].start+1 && text[toks[i].start] == c
	}
	for i, t := range toks {
		if !char(i, '?') {
			continue
		}
		m := listMarker{n: len(out), open: t.start, end: t.end}
		op := i - 1
		if char(op, '(') && char(i+1, ')') {
			m.open, m.end = toks[op].start, toks[i+1].end
			op--
		}
		if m.in = word(op, "IN") && !char(op-1, '.'); m.in {
			if m.not = word(op-1, "NOT"); m.not {
				op--
			}
			m.start = toks[op].start
		}
		out = append(out, m)
	}
	return out
}

// token is a piece of SQL text: a word, a quoted string or name, or one other
// character. "??" is one token, so that it is no marker.
type token struct {
	start, end int
	word       bool
}

// lex splits text into tokens, without its white space and comments.
func lex(text string, feats dialect.Feature) []token {
	var toks []token
	for i := 0; i < len(text); {
		start := i
		n := OpaqueLen(text, i, feats)
		switch c := text[i]; {
		case n > 0:
			i += n
			if c == '-' || c == '/' || c == '#' {
				continue
			}
			toks = append(toks, token{start: start, end: i})
		case c == ' ' || c >= '\t' && c <= '\r':
			i++
		case wordByte(c):
			for i < len(text) && wordByte(text[i]) {
				i++
			}
			toks = append(toks, token{start: start, end: i, word: true})
		default:
			i++
			if c == '?' && i < len(text) && text[i] == '?' {
				i++
			}
			toks = append(toks, token{start: start, end: i})
		}
	}
	return toks
}
