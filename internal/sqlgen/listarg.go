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
			b.WriteString(emptySet(d, m.not, m.cols))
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
// IN and true for NOT IN whatever is to the left of it, NULL included. cols is the
// number of values to the left, which the columns of a subquery have to match. A
// database with arrays types those columns before it compares them, so it gets an
// empty array, which takes the type of the left side, a row's included.
func emptySet(d dialect.Dialect, not bool, cols int) string {
	array := d.Features().Has(dialect.FeatArray)
	switch {
	case array && not:
		return "<> ALL ('{}')"
	case array:
		return "= ANY ('{}')"
	}
	set := "IN (SELECT NULL" + strings.Repeat(", NULL", cols-1) + " WHERE 1=0)"
	if not {
		return "NOT " + set
	}
	return set
}

// MatchesAll reports whether e is true for every row because all it tests are empty lists:
// a column, or a row of columns, that is NOT IN one, say (see EmptyList).
func (e Expr) MatchesAll(d dialect.Dialect) bool {
	value, ok := e.EmptyList(d)
	return ok && value
}

// EmptyList reports whether e has the same value for every row, and which, because it is
// made of nothing but columns, or rows of columns, that are IN an empty list, which is
// false, or NOT IN one, joined by AND, OR, NOT and parentheses. Comments don't count.
func (e Expr) EmptyList(d dialect.Dialect) (value, ok bool) {
	if !e.Raw || len(e.Args) == 0 {
		return false, false
	}
	p := emptyLists{text: e.SQL, toks: lex(e.SQL, d.Features()), markers: listMarkers(e.SQL, d.Features()), args: e.Args}
	for len(p.toks) > 0 && p.is(len(p.toks)-1, ";") {
		p.toks = p.toks[:len(p.toks)-1]
	}
	value, next := p.either(0)
	return value && next == len(p.toks), next > 0 && next == len(p.toks)
}

// emptyLists reads a condition that tests nothing but empty lists. Its methods read a part
// of the condition from the token at i, and return its value and the index of the token
// after it, or 0 when there is something else.
type emptyLists struct {
	text    string
	toks    []token
	markers []listMarker
	args    []any
}

// is reports whether the token at i is s, a word in any case.
func (p *emptyLists) is(i int, s string) bool {
	return i < len(p.toks) && strings.EqualFold(p.text[p.toks[i].start:p.toks[i].end], s)
}

// either reads parts joined by OR.
func (p *emptyLists) either(i int) (bool, int) {
	value, next := p.both(i)
	for next > 0 && p.is(next, "OR") {
		var v bool
		v, next = p.both(next + 1)
		value = value || v
	}
	return value, next
}

// both reads parts joined by AND.
func (p *emptyLists) both(i int) (bool, int) {
	value, next := p.part(i)
	for next > 0 && p.is(next, "AND") {
		var v bool
		v, next = p.part(next + 1)
		value = value && v
	}
	return value, next
}

// part reads a test, one after NOT, or a condition in parentheses.
func (p *emptyLists) part(i int) (bool, int) {
	if p.is(i, "NOT") {
		value, next := p.part(i + 1)
		return !value, next
	}
	if value, next := p.test(i); next > 0 {
		return value, next
	}
	if p.is(i, "(") {
		if value, next := p.either(i + 1); next > 0 && p.is(next, ")") {
			return value, next + 1
		}
	}
	return false, 0
}

// test reads a column, or a row of them, that is IN or NOT IN an empty list.
func (p *emptyLists) test(i int) (bool, int) {
	op := p.columns(i)
	if op == 0 || op == len(p.toks) {
		return false, 0
	}
	m := slices.IndexFunc(p.markers, func(m listMarker) bool { return m.in && m.start == p.toks[op].start })
	if m < 0 {
		return false, 0
	}
	at := argIndex(p.args, p.markers[m].n)
	if at < 0 {
		return false, 0
	}
	if list, ok := listOf(p.args[at]); !ok || list.Len() > 0 {
		return false, 0
	}
	next := op
	for next < len(p.toks) && p.toks[next].start < p.markers[m].end {
		next++
	}
	return p.markers[m].not, next
}

// columns reads a column name, quoted or not, qualified or not, or several in parentheses,
// and returns the index of the token after it, or 0.
func (p *emptyLists) columns(i int) int {
	if p.is(i, "(") {
		next := p.columns(i + 1)
		for next > 0 && p.is(next, ",") {
			next = p.columns(next + 1)
		}
		if next == 0 || !p.is(next, ")") {
			return 0
		}
		return next + 1
	}
	for ; i < len(p.toks); i += 2 {
		if t := p.toks[i]; !t.word && (t.end-t.start < 2 || strings.IndexByte("\"`[", p.text[t.start]) < 0) {
			return 0
		}
		if !p.is(i+1, ".") {
			return i + 1
		}
	}
	return 0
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
	// cols is the number of values to the left of the IN, 2 for (a, b).
	cols int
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
			m.cols = rowWidth(text, toks[:op])
		}
		out = append(out, m)
	}
	return out
}

// beforeRow are the words that a row of values can follow in a condition. After any
// other word, a parenthesis holds the arguments of a function.
var beforeRow = []string{"AND", "OR", "XOR", "NOT", "WHERE", "HAVING", "ON", "CASE", "WHEN", "THEN", "ELSE", "SELECT", "BY", "ROW"}

// rowWidth returns the number of values of the expression that toks, tokens of
// text, end in: the elements of (a, b), and 1 for anything but a row.
func rowWidth(text string, toks []token) int {
	str := func(i int) string { return text[toks[i].start:toks[i].end] }
	end := len(toks) - 1
	if end < 0 || str(end) != ")" {
		return 1
	}
	depth, open, cols := 0, end, 1
	for ; open >= 0; open-- {
		switch s := str(open); {
		case s == ")":
			depth++
		case s == "(":
			depth--
		case s == "," && depth == 1:
			cols++
		}
		if depth == 0 {
			break
		}
	}
	if open < 0 {
		return 1
	}
	if open > 0 {
		before := toks[open-1]
		name := before.word || strings.IndexByte("\"`[", text[before.start]) >= 0
		if name && !slices.ContainsFunc(beforeRow, func(w string) bool { return strings.EqualFold(w, str(open-1)) }) {
			return 1
		}
	}
	switch first := str(open + 1); {
	case strings.EqualFold(first, "SELECT"), strings.EqualFold(first, "WITH"):
		return 1
	case cols == 1 && first == "(":
		return rowWidth(text, toks[open+1:end])
	}
	return cols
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
