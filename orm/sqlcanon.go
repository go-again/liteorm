package orm

import (
	"slices"
	"strconv"
	"strings"
)

// canonicalSQL renders a boolean SQL expression (an index predicate or key
// expression) in a canonical form, so the text a model renders and the text a
// catalog reports for the same expression compare equal. It:
//
//   - lowercases keywords and identifiers and removes identifier quoting
//     ("x", `x`, [x]) — an empty or unterminated quoted name keeps its source
//     text; string literals are kept verbatim, spaces and case included;
//   - drops Postgres casts (x::text, 'a'::character varying, x::numeric(10,2))
//     and SQL Server's N'…' literal prefix; a quoted number cast to a numeric
//     type ('-1'::integer) becomes the number;
//   - spells != as <>, ~~ as LIKE, x IN (a, b) as x = a OR x = b (one element:
//     x = a), x NOT IN (a, b) as x <> a AND x <> b, x BETWEEN a AND b as
//     x >= a AND x <= b and x NOT BETWEEN a AND b as x < a OR x > b — the forms
//     Postgres and SQL Server store — and = ANY (ARRAY[…]) as IN (…);
//   - removes only parentheses that cannot change the meaning: ones wrapping the
//     whole expression, an operand of AND/OR (an OR operand of AND keeps them),
//     a single token or a signed number.
//
// It is not a full SQL parser: expressions it can't see through keep their
// structure, so two spellings it doesn't recognise as equal compare unequal
// (reported as a difference, never silently merged).
func canonicalSQL(s string) string {
	return canonExpr(rewriteTokens(tokenizeSQL(s)))
}

// sqlTok is one SQL token: a string literal (lit, kept verbatim) or a
// lowercased word, number or operator.
type sqlTok struct {
	s   string
	lit bool
}

func isWordByte(c byte) bool {
	return c == '_' || c == '$' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func tokenizeSQL(s string) []sqlTok {
	var out []sqlTok
	quoted := func(i int, closeCh byte) (string, int) {
		var b strings.Builder
		j := i + 1
		for ; j < len(s); j++ {
			if s[j] == closeCh {
				if j+1 < len(s) && s[j+1] == closeCh {
					b.WriteByte(closeCh)
					j++
					continue
				}
				break
			}
			b.WriteByte(s[j])
		}
		return b.String(), j
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		case c == '\'':
			_, j := quoted(i, '\'')
			out = append(out, sqlTok{s: s[i:min(j+1, len(s))], lit: true})
			i = j
		case c == '"' || c == '`':
			v, j := quoted(i, c)
			out = append(out, identTok(v, s[i:min(j+1, len(s))]))
			i = j
		case c == '[' && (len(out) == 0 || out[len(out)-1].s != "array") && !strings.HasPrefix(s[i:], "[]"):
			v, j := quoted(i, ']')
			out = append(out, identTok(v, s[i:min(j+1, len(s))]))
			i = j
		case isWordByte(c):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			w := strings.ToLower(s[i:j])
			if w == "n" && j < len(s) && s[j] == '\'' {
				i = j - 1 // SQL Server N'…' literal: the prefix doesn't change the value
				continue
			}
			out = append(out, sqlTok{s: w})
			i = j - 1
		default:
			op := string(c)
			for _, m := range []string{"!~~*", "!~~", "~~*", "::", "<>", "!=", "<=", ">=", "||", "~~", "[]"} {
				if strings.HasPrefix(s[i:], m) {
					op = m
					break
				}
			}
			out = append(out, sqlTok{s: op})
			i += len(op) - 1
		}
	}
	return out
}

// identTok is the token of a quoted identifier: its name, lowercased. An empty
// name ("" or an unterminated quote) keeps its source text, so no token is
// ever empty.
func identTok(name, src string) sqlTok {
	if name == "" {
		return sqlTok{s: src}
	}
	return sqlTok{s: strings.ToLower(name)}
}

// castTypeTail lists the words that may continue a multi-word type name after
// its first word in a Postgres cast.
var castTypeTail = map[string][]string{
	"character": {"varying"},
	"double":    {"precision"},
	"timestamp": {"with", "without", "time", "zone"},
	"time":      {"with", "without", "time", "zone"},
	"bit":       {"varying"},
	"interval":  {"year", "month", "day", "hour", "minute", "second", "to"},
}

// numericTypes lists the Postgres type names (first word) whose casts of a
// quoted number denote that number.
var numericTypes = map[string]bool{
	"smallint": true, "integer": true, "int": true, "bigint": true, "int2": true, "int4": true, "int8": true,
	"numeric": true, "decimal": true, "real": true, "double": true, "float4": true, "float8": true,
}

// quotedNumber returns the tokens of the number a string literal holds ('-1'
// gives -, 1), or false when it holds something else.
func quotedNumber(lit string) ([]sqlTok, bool) {
	v := strings.TrimSuffix(strings.TrimPrefix(lit, "'"), "'")
	sign := ""
	if strings.HasPrefix(v, "-") || strings.HasPrefix(v, "+") {
		sign, v = v[:1], v[1:]
	}
	if v == "" || (v[0] < '0' || v[0] > '9') && v[0] != '.' {
		return nil, false
	}
	if _, err := strconv.ParseFloat(v, 64); err != nil {
		return nil, false
	}
	if sign == "-" {
		return []sqlTok{{s: "-"}, {s: strings.ToLower(v)}}, true
	}
	return []sqlTok{{s: strings.ToLower(v)}}, true
}

// isSignedNumber reports whether t is a sign followed by a number, as SQL
// Server stores a negative constant: (-1).
func isSignedNumber(t []sqlTok) bool {
	return len(t) == 2 && !t[0].lit && (t[0].s == "-" || t[0].s == "+") && !t[1].lit && t[1].s != "" && t[1].s[0] >= '0' && t[1].s[0] <= '9'
}

// rewriteTokens drops casts and maps operator spellings to one form.
func rewriteTokens(t []sqlTok) []sqlTok {
	var out []sqlTok
	for i := 0; i < len(t); i++ {
		tk := t[i]
		if tk.lit {
			out = append(out, tk)
			continue
		}
		switch tk.s {
		case "::":
			if i+1 >= len(t) {
				continue
			}
			i++
			typ := t[i].s
			// Skip the rest of the type: a type modifier (varchar(255),
			// numeric(10,2), timestamp(3)), the words that continue a
			// multi-word name (timestamp(3) with time zone) and an array
			// suffix.
		typeRest:
			for i+1 < len(t) && !t[i+1].lit {
				switch next := t[i+1].s; {
				case next == "(":
					end := closing(t, i+1)
					if end < 0 {
						break typeRest
					}
					i = end
				case next == "[]" || slices.Contains(castTypeTail[typ], next):
					i++
				default:
					break typeRest
				}
			}
			if n := len(out); n > 0 && out[n-1].lit && numericTypes[typ] {
				if num, ok := quotedNumber(out[n-1].s); ok { // '-1'::integer
					out = append(out[:n-1], num...)
				}
			}
		case "!=":
			out = append(out, sqlTok{s: "<>"})
		case "~~":
			out = append(out, sqlTok{s: "like"})
		case "!~~":
			out = append(out, sqlTok{s: "not"}, sqlTok{s: "like"})
		case "~~*":
			out = append(out, sqlTok{s: "ilike"})
		case "!~~*":
			out = append(out, sqlTok{s: "not"}, sqlTok{s: "ilike"})
		default:
			out = append(out, tk)
		}
	}
	return rewriteAnyArray(out)
}

// rewriteAnyArray spells x = ANY (ARRAY[a, b]) as x IN (a, b) and
// x <> ALL (ARRAY[a, b]) as x NOT IN (a, b) — Postgres's rendering of IN lists.
// The array may sit in further parentheses, as Postgres writes it once a cast
// on the array has been dropped: ANY ((ARRAY['a'::character varying])::text[]).
func rewriteAnyArray(t []sqlTok) []sqlTok {
	for i := 0; i+5 < len(t); i++ {
		op, q := t[i].s, t[i+1].s
		anyArray := op == "=" && q == "any" || op == "<>" && q == "all"
		if t[i].lit || !anyArray || t[i+2].s != "(" {
			continue
		}
		k := i + 3 // past ANY's own parenthesis
		for k < len(t) && !t[k].lit && t[k].s == "(" {
			k++
		}
		opens := k - (i + 2)
		if k+1 >= len(t) || t[k].s != "array" || t[k+1].s != "[" {
			continue
		}
		end := slices.IndexFunc(t[k+2:], func(x sqlTok) bool { return !x.lit && x.s == "]" })
		if end < 0 {
			continue
		}
		items := t[k+2 : k+2+end]
		after := k + 2 + end + 1 // past ]
		if after+opens > len(t) || slices.ContainsFunc(t[after:after+opens], func(x sqlTok) bool { return x.lit || x.s != ")" }) {
			continue
		}
		repl := []sqlTok{{s: "in"}, {s: "("}}
		if op == "<>" {
			repl = []sqlTok{{s: "not"}, {s: "in"}, {s: "("}}
		}
		repl = append(append(repl, items...), sqlTok{s: ")"})
		t = slices.Concat(t[:i], repl, t[after+opens:])
	}
	return t
}

// closing returns the index of the parenthesis closing the one at t[i], or -1.
func closing(t []sqlTok, i int) int {
	depth := 0
	for j := i; j < len(t); j++ {
		if t[j].lit {
			continue
		}
		switch t[j].s {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// stripWrap removes parentheses wrapping the whole token list.
func stripWrap(t []sqlTok) []sqlTok {
	for len(t) >= 2 && !t[0].lit && t[0].s == "(" && closing(t, 0) == len(t)-1 {
		t = t[1 : len(t)-1]
	}
	return t
}

// splitTop splits t at top-level occurrences of the keyword kw. An AND that
// belongs to BETWEEN … AND … is not a split point.
func splitTop(t []sqlTok, kw string) [][]sqlTok {
	var out [][]sqlTok
	depth, between, start := 0, 0, 0
	for i, tk := range t {
		if tk.lit {
			continue
		}
		switch tk.s {
		case "(":
			depth++
		case ")":
			depth--
		case "between":
			if depth == 0 {
				between++
			}
		case kw:
			if depth != 0 {
				continue
			}
			if kw == "and" && between > 0 {
				between--
				continue
			}
			out = append(out, t[start:i])
			start = i + 1
		}
	}
	return append(out, t[start:])
}

func canonExpr(t []sqlTok) string {
	s, _ := canonExprOr(t)
	return s
}

// canonExprOr renders t canonically and reports whether the result is an OR at
// the top level (and so needs parentheses as an operand of AND).
func canonExprOr(t []sqlTok) (string, bool) {
	t = stripWrap(t)
	if ors := splitTop(t, "or"); len(ors) > 1 {
		parts := make([]string, len(ors))
		for i, p := range ors {
			parts[i] = canonExpr(p)
		}
		return strings.Join(parts, " or "), true
	}
	if ands := splitTop(t, "and"); len(ands) > 1 {
		parts := make([]string, len(ands))
		for i, p := range ands {
			var or bool
			if parts[i], or = canonExprOr(p); or {
				parts[i] = "(" + parts[i] + ")"
			}
		}
		return strings.Join(parts, " and "), false
	}
	if x, ok := expandComparison(t); ok {
		return canonExprOr(x)
	}
	return canonAtom(t), false
}

// predicateWords may not appear in the left operand of an expanded IN or
// BETWEEN: an operand holding one is left as written.
var predicateWords = []string{"not", "and", "or", "between", "in", "is", "like", "ilike", "case", "exists", "select"}

// expandComparison spells a predicate with no top-level AND/OR the way Postgres
// and SQL Server store it: x IN (a, b) as (x = a OR x = b), x NOT IN (a, b) as
// (x <> a AND x <> b), x BETWEEN a AND b as (x >= a AND x <= b) and
// x NOT BETWEEN a AND b as (x < a OR x > b). It reports false for any other
// expression, a subquery list included.
func expandComparison(t []sqlTok) ([]sqlTok, bool) {
	i := findTopComparison(t)
	if i < 0 {
		return nil, false
	}
	lhs, neg := t[:i], false
	if n := len(lhs); n > 0 && !lhs[n-1].lit && lhs[n-1].s == "not" {
		lhs, neg = lhs[:n-1], true
	}
	if len(lhs) == 0 || slices.ContainsFunc(lhs, func(x sqlTok) bool { return !x.lit && slices.Contains(predicateWords, x.s) }) {
		return nil, false
	}
	if t[i].s == "in" {
		return expandIn(lhs, t[i+1:], neg)
	}
	return expandBetween(lhs, t[i+1:], neg)
}

// findTopComparison returns the index of the first IN or BETWEEN keyword of t
// outside parentheses, or -1.
func findTopComparison(t []sqlTok) int {
	depth := 0
	for i, tk := range t {
		if tk.lit {
			continue
		}
		switch tk.s {
		case "(":
			depth++
		case ")":
			depth--
		case "in", "between":
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// expandIn expands lhs [NOT] IN rest, where rest must be one parenthesised
// list of values, none of them empty or a subquery.
func expandIn(lhs, rest []sqlTok, neg bool) ([]sqlTok, bool) {
	if len(rest) == 0 || rest[0].s != "(" || closing(rest, 0) != len(rest)-1 {
		return nil, false
	}
	items := splitTopComma(rest[1 : len(rest)-1])
	op, join := "=", "or"
	if neg {
		op, join = "<>", "and"
	}
	terms := make([][]sqlTok, len(items))
	for k, it := range items {
		if len(it) == 0 || !it[0].lit && it[0].s == "select" {
			return nil, false
		}
		terms[k] = compareTo(lhs, op, it)
	}
	return joinTerms(join, terms...), true
}

// expandBetween expands lhs [NOT] BETWEEN rest, where rest must be
// "lo AND hi" with exactly one top-level AND.
func expandBetween(lhs, rest []sqlTok, neg bool) ([]sqlTok, bool) {
	k := slices.IndexFunc(rest, func(x sqlTok) bool { return !x.lit && x.s == "and" })
	if k <= 0 || k == len(rest)-1 || len(splitTop(rest, "and")) != 2 {
		return nil, false
	}
	lo, hi := rest[:k], rest[k+1:]
	if neg {
		return joinTerms("or", compareTo(lhs, "<", lo), compareTo(lhs, ">", hi)), true
	}
	return joinTerms("and", compareTo(lhs, ">=", lo), compareTo(lhs, "<=", hi)), true
}

// joinTerms joins terms with the keyword join, in parentheses.
func joinTerms(join string, terms ...[]sqlTok) []sqlTok {
	out := []sqlTok{{s: "("}}
	for k, term := range terms {
		if k > 0 {
			out = append(out, sqlTok{s: join})
		}
		out = append(out, term...)
	}
	return append(out, sqlTok{s: ")"})
}

// compareTo renders lhs op v.
func compareTo(lhs []sqlTok, op string, v []sqlTok) []sqlTok {
	return slices.Concat(lhs, []sqlTok{{s: op}}, v)
}

// canonAtom renders an expression with no top-level AND/OR. A parenthesised
// group that is not a function's argument list is canonicalised recursively and
// keeps its parentheses unless it is a single token.
func canonAtom(t []sqlTok) string {
	var b strings.Builder
	write := func(s string) {
		if b.Len() > 0 && s != ")" && s != "," && !strings.HasSuffix(b.String(), "(") {
			b.WriteByte(' ')
		}
		b.WriteString(s)
	}
	for i := 0; i < len(t); i++ {
		tk := t[i]
		if tk.lit || tk.s != "(" {
			write(tk.s)
			continue
		}
		end := closing(t, i)
		if end < 0 {
			write(tk.s)
			continue
		}
		inner := t[i+1 : end]
		call := i > 0 && !t[i-1].lit && t[i-1].s != "" && isWordByte(t[i-1].s[0]) && !slices.Contains([]string{"not", "and", "or", "when", "then", "else", "is", "in"}, t[i-1].s)
		switch {
		case call:
			args := splitTopComma(inner)
			parts := make([]string, len(args))
			for k, a := range args {
				parts[k] = canonExpr(a)
			}
			b.WriteString("(" + strings.Join(parts, ", ") + ")") // no space: a call's argument list
		case len(stripWrap(inner)) == 1 || isSignedNumber(stripWrap(inner)):
			write(canonExpr(inner))
		default:
			write("(" + canonExpr(inner) + ")")
		}
		i = end
	}
	return b.String()
}

func splitTopComma(t []sqlTok) [][]sqlTok {
	var out [][]sqlTok
	depth, start := 0, 0
	for i, tk := range t {
		if tk.lit {
			continue
		}
		switch tk.s {
		case "(":
			depth++
		case ")":
			depth--
		case ",":
			if depth == 0 {
				out = append(out, t[start:i])
				start = i + 1
			}
		}
	}
	return append(out, t[start:])
}
