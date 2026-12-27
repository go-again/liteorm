package orm

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// sqlSyntax is a set of the ways dialects differ in reading an expression.
type sqlSyntax uint8

const (
	// foldAll matches an identifier in any letter case, quoted or not.
	foldAll sqlSyntax = 1 << iota
	// escapeStrings reads E'…' as a string in which a backslash escapes the next
	// character (dialect.SchemaRules.EscapeString).
	escapeStrings
	// backslashEscapes reads a backslash in a '…' string as an escape of the
	// next character, so the literal is compared by its value
	// (dialect.FeatBackslashEscapes).
	backslashEscapes
	// nestedComments and hashComments read comments as dialect.FeatNestedComment and
	// dialect.FeatHashComment say, and bracketQuotes reads [x] as a quoted identifier when
	// it looks for them (dialect.FeatBracketQuote).
	nestedComments
	hashComments
	bracketQuotes
	// foldUnquoted, a syntax without foldAll, folds an unquoted identifier to lower
	// case and keeps a quoted one as it is: "Name" and name are different columns
	// (dialect.SchemaRules.FoldsUnquotedIdentifiers).
	foldUnquoted sqlSyntax = 0
)

// syntaxFeatures are the flags of a dialect that are a syntax too.
var syntaxFeatures = map[sqlSyntax]dialect.Feature{
	backslashEscapes: dialect.FeatBackslashEscapes, nestedComments: dialect.FeatNestedComment,
	hashComments: dialect.FeatHashComment, bracketQuotes: dialect.FeatBracketQuote,
}

// syntaxOf returns how d reads an expression.
func syntaxOf(d dialect.Dialect) sqlSyntax {
	syn := foldAll
	if sqlgen.SchemaRules(d).FoldsUnquotedIdentifiers {
		syn = foldUnquoted
	}
	if sqlgen.SchemaRules(d).EscapeString {
		syn |= escapeStrings
	}
	for s, feat := range syntaxFeatures {
		if d.Features().Has(feat) {
			syn |= s
		}
	}
	return syn
}

// features returns the flags of syn that sqlgen reads a fragment by.
func (syn sqlSyntax) features() (feats dialect.Feature) {
	for s, feat := range syntaxFeatures {
		if syn&s != 0 {
			feats |= feat
		}
	}
	return feats
}

// canonicalSQL renders a boolean SQL expression (an index predicate or key
// expression) in a canonical form, so the text a model renders and the text a
// catalog reports for the same expression compare equal. It:
//
//   - leaves out comments;
//   - lowercases keywords and unquoted identifiers, and drops the quoting ("x",
//     `x`, [x]) of an identifier that reads the same without it. Any other
//     quoted identifier (one with a space, one that is a keyword, one whose
//     capitals count under syn) stays quoted, as "x"; an empty or unterminated
//     quoted name keeps its source text. String literals are kept verbatim,
//     spaces and case included, but an escape string (E'a\\b', under
//     escapeStrings) becomes the plain literal of its value, 'a\b', as Postgres
//     reports it with standard_conforming_strings on;
//   - drops the Postgres casts a catalog adds: every cast of a constant or of an
//     array of constants ('a'::character varying, a quoted number cast to a
//     numeric type becoming the number), and an unmodified cast of any other
//     operand to text, character varying, numeric or double precision, the
//     types Postgres widens a column to in order to compare it. Any other cast
//     (x::integer, x::numeric(10,2)) can change the value, so it is kept, under
//     one spelling of its type. SQL Server's N'…' literal prefix is dropped;
//   - spells != as <>, ~~ as LIKE, x IN (a, b) as x = a OR x = b (one element:
//     x = a), x NOT IN (a, b) as x <> a AND x <> b, x BETWEEN a AND b as
//     x >= a AND x <= b and x NOT BETWEEN a AND b as x < a OR x > b — the forms
//     Postgres and SQL Server store — and = ANY (ARRAY[…]) as IN (…);
//   - removes only parentheses that cannot change the meaning: ones wrapping the
//     whole expression, an operand of AND/OR (an OR operand of AND keeps them),
//     a single token, a function call or a signed number.
//
// It is not a full SQL parser: expressions it can't see through keep their
// structure, so two spellings it doesn't recognize as equal compare unequal
// (reported as a difference, never silently merged).
func canonicalSQL(s string, syn sqlSyntax) string {
	return canonExpr(rewriteTokens(tokenizeSQL(s, syn)))
}

// oneExpression reports whether s, a predicate read from d's catalog, can stand
// in a statement as written: it holds no statement separator or comment and
// closes every quote and parenthesis it opens. An empty s does too.
func oneExpression(d dialect.Dialect, s string) bool {
	quotes := map[byte]byte{'\'': '\'', '"': '"', '`': '`'}
	if d.Features().Has(dialect.FeatBracketQuote) {
		quotes['['] = ']'
	}
	backslashes := d.Features().Has(dialect.FeatBackslashEscapes)
	depth := 0
	for i := 0; i < len(s); i++ {
		if end, ok := quotes[s[i]]; ok {
			escapes := backslashes && end != '`' // a backslash escapes in a '…' or "…" string
			for i++; ; i++ {
				if i >= len(s) {
					return false // an unterminated quote
				}
				if escapes && s[i] == '\\' {
					i++
					continue
				}
				if s[i] != end {
					continue
				}
				if i+1 >= len(s) || s[i+1] != end {
					break
				}
				i++ // a doubled quote is part of the text
			}
			continue
		}
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			return false
		case '-', '/':
			if next := s[i+1:]; s[i] == '-' && strings.HasPrefix(next, "-") || s[i] == '/' && strings.HasPrefix(next, "*") {
				return false
			}
		}
		if depth < 0 {
			return false
		}
	}
	return depth == 0
}

// sqlTok is one SQL token: a string literal (lit, kept verbatim), a lowercased
// word, number or operator, or an identifier that needs its quotes, as "x".
type sqlTok struct {
	s   string
	lit bool
}

// isWordByte reports whether c can be part of an unquoted word or number. Every
// byte of a non-ASCII character is: SQL identifiers may hold letters of any
// script.
func isWordByte(c byte) bool {
	return c >= 0x80 || c == '_' || c == '$' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// lowerASCII lowercases the ASCII letters of s and keeps every other byte, as
// databases fold identifiers.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func tokenizeSQL(s string, syn sqlSyntax) []sqlTok {
	s = sqlgen.StripComments(s, syn.features())
	var out []sqlTok
	quoted := func(i int, closeCh byte) (string, int) {
		var b strings.Builder
		j := i + 1
		for ; j < len(s); j++ {
			if closeCh == '"' && syn&backslashEscapes != 0 && s[j] == '\\' && j+1 < len(s) {
				b.WriteString(s[j : j+2]) // where "…" is a string, \" does not close it
				j++
				continue
			}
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
		case c == ' ' || c >= '\t' && c <= '\r':
		case c == '\'' && syn&backslashEscapes != 0:
			if v, end, ok := backslashString(s, i); ok {
				out = append(out, sqlTok{s: sqlLiteral(v), lit: true})
				i = end
				continue
			}
			out = append(out, sqlTok{s: s[i:], lit: true}) // a literal left open
			i = len(s)
		case c == '\'':
			_, j := quoted(i, '\'')
			out = append(out, sqlTok{s: s[i:min(j+1, len(s))], lit: true})
			i = j
		case c == '"' || c == '`':
			v, j := quoted(i, c)
			out = append(out, identTok(v, s[i:min(j+1, len(s))], syn))
			i = j
		case c == '[' && (len(out) == 0 || out[len(out)-1].s != "array") && !strings.HasPrefix(s[i:], "[]"):
			v, j := quoted(i, ']')
			out = append(out, identTok(v, s[i:min(j+1, len(s))], syn))
			i = j
		case isWordByte(c):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			w := lowerASCII(s[i:j])
			if w == "n" && j < len(s) && s[j] == '\'' {
				i = j - 1 // SQL Server N'…' literal: the prefix doesn't change the value
				continue
			}
			if w == "e" && j < len(s) && s[j] == '\'' && syn&escapeStrings != 0 {
				if v, end, ok := escapeString(s, j); ok {
					out = append(out, sqlTok{s: "'" + strings.ReplaceAll(v, "'", "''") + "'", lit: true})
					i = end
					continue
				}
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

// sqlLiteral is the standard literal of v, '…' with each quote doubled.
func sqlLiteral(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

// backslashString decodes the string literal that opens at the quote s[i] under
// backslash escapes (MySQL), and returns its value and the position of its
// closing quote; ok is false for a literal left open. A doubled quote is a
// quote; \0, \b, \n, \r, \t and \Z are NUL, backspace, line feed, carriage
// return, tab and Ctrl-Z; \% and \_ keep their backslash, as LIKE reads them;
// any other escaped character stands for itself.
func backslashString(s string, i int) (value string, end int, ok bool) {
	var b strings.Builder
	for i++; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'':
			if i+1 >= len(s) || s[i+1] != '\'' {
				return b.String(), i, true
			}
			i++ // a doubled quote is part of the text
			b.WriteByte(c)
		case c != '\\':
			b.WriteByte(c)
		case i+1 >= len(s):
			return "", 0, false
		default:
			i++
			if k := strings.IndexByte("0bnrtZ", s[i]); k >= 0 {
				b.WriteByte("\x00\b\n\r\t\x1a"[k])
			} else {
				if s[i] == '%' || s[i] == '_' {
					b.WriteByte('\\')
				}
				b.WriteByte(s[i])
			}
		}
	}
	return "", 0, false
}

// escapeString decodes the string that opens at the quote s[i] of an E'…'
// literal, and returns its value and the position of its closing quote. ok is false
// for one Postgres refuses or reads by its version: an unterminated string, a
// malformed \u or \U escape, a zero character, and \v.
func escapeString(s string, i int) (value string, end int, ok bool) {
	var b strings.Builder
	var high rune // the first half of a surrogate pair, whose other half must follow
	for i++; i < len(s); i++ {
		c := s[i]
		if high != 0 && (c != '\\' || i+1 >= len(s) || s[i+1] != 'u' && s[i+1] != 'U') {
			return "", 0, false
		}
		if c == '\'' {
			if i+1 >= len(s) || s[i+1] != '\'' {
				return b.String(), i, true
			}
			i++ // a doubled quote is part of the text
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		// digits reads up to n digits of base from s[i:] and moves i to the last.
		digits := func(n, base int) (rune, int) {
			j := i
			for j < min(len(s), i+n) {
				if _, err := strconv.ParseUint(s[j:j+1], base, 8); err != nil {
					break
				}
				j++
			}
			v, _ := strconv.ParseUint(s[i:j], base, 32) // no digits: 0
			read := j - i
			i = j - 1
			return rune(v), read
		}
		switch c = s[i]; {
		case c == 'v':
			return "", 0, false
		case strings.IndexByte("bfnrt", c) >= 0:
			b.WriteByte("\b\f\n\r\t"[strings.IndexByte("bfnrt", c)])
		case c >= '0' && c <= '7':
			v, _ := digits(3, 8)
			if byte(v) == 0 {
				return "", 0, false
			}
			b.WriteByte(byte(v))
		case c == 'x':
			i++
			v, read := digits(2, 16)
			switch {
			case read == 0: // no hexadecimal escape: the x itself
				b.WriteByte('x')
			case v == 0:
				return "", 0, false
			default:
				b.WriteByte(byte(v))
			}
		case c == 'u' || c == 'U':
			n := map[byte]int{'u': 4, 'U': 8}[c]
			i++
			v, read := digits(n, 16)
			if high != 0 {
				v, high = utf16.DecodeRune(high, v), 0
				if v == utf8.RuneError {
					return "", 0, false
				}
			} else if v >= 0xD800 && v < 0xDC00 {
				high = v
				if read == n {
					continue
				}
			}
			if read != n || v == 0 || !utf8.ValidRune(v) {
				return "", 0, false
			}
			b.WriteRune(v)
		default:
			b.WriteByte(c)
		}
	}
	return "", 0, false
}

// structuralWords are the words canonicalSQL reads as part of the expression's
// structure, or as a constant. An identifier so named keeps its quotes.
var structuralWords = []string{
	"and", "or", "not", "in", "is", "like", "ilike", "between", "any", "all", "array", "null",
	"true", "false", "case", "when", "then", "else", "end", "exists", "select",
}

// identTok is the token of a quoted identifier: its bare name when an unquoted
// word would mean the same identifier under syn, else the name in double
// quotes. An empty name ("" or an unterminated quote) keeps its source text, so
// no token is ever empty.
func identTok(name, src string, syn sqlSyntax) sqlTok {
	if name == "" {
		return sqlTok{s: src}
	}
	if syn&foldAll != 0 {
		name = lowerASCII(name)
	}
	if plainIdent(name) && !slices.Contains(structuralWords, name) {
		return sqlTok{s: name}
	}
	return sqlTok{s: `"` + strings.ReplaceAll(name, `"`, `""`) + `"`}
}

// plainIdent reports whether name, unquoted, is one word that lowercasing
// leaves as it is.
func plainIdent(name string) bool {
	for i := range len(name) {
		c := name[i]
		if !isWordByte(c) || c == '.' || c >= 'A' && c <= 'Z' || i == 0 && (c == '$' || isDigit(c)) {
			return false
		}
	}
	return name != ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// canonicalIdent is the pattern of an identifier in canonicalSQL form.
const canonicalIdent = `("(?:[^"]|"")+"|[^\s"()]+)`

// identName returns the name of an identifier in canonicalSQL form.
func identName(canonical string) string {
	if v, ok := strings.CutPrefix(canonical, `"`); ok {
		return strings.ReplaceAll(strings.TrimSuffix(v, `"`), `""`, `"`)
	}
	return canonical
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

// numericTypes lists the types, by catalog name, whose casts of a quoted number
// denote that number.
var numericTypes = map[string]bool{
	"smallint": true, "integer": true, "bigint": true, "numeric": true, "real": true, "double precision": true,
}

// wideningTypes are the types Postgres casts a column to, without a type
// modifier, to compare it with an operand of a wider type: a varchar as text, an
// integer as numeric or double precision.
var wideningTypes = []string{"text", "character varying", "numeric", "double precision"}

// typeAliases maps a Postgres type name to the one its catalog prints.
var typeAliases = map[string]string{
	"int": "integer", "int4": "integer", "int8": "bigint", "int2": "smallint",
	"float": "double precision", "float8": "double precision", "float4": "real",
	"decimal": "numeric", "bool": "boolean", "varchar": "character varying", "char": "character",
	"timestamp": "timestamp without time zone", "timestamptz": "timestamp with time zone",
	"time": "time without time zone", "timetz": "time with time zone",
}

// castType is the type of a cast: its canonical name, its modifier ("(10,2)",
// or "") and whether it is an array.
type castType struct {
	name, mod string
	array     bool
}

// parseCastType reads the type that starts at t[i] and returns it with the
// index of its last token: the name and the words that continue a multi-word
// one, a type modifier wherever it stands (varchar(255), timestamp(3) with time
// zone) and an array suffix.
func parseCastType(t []sqlTok, i int) (castType, int) {
	first := t[i].s
	words := []string{first}
	var ct castType
	for i+1 < len(t) && !t[i+1].lit {
		next := t[i+1].s
		if next == "(" {
			end := closing(t, i+1)
			if end < 0 {
				break
			}
			for _, m := range t[i+1 : end+1] {
				ct.mod += m.s
			}
			i = end
			continue
		}
		if next == "[]" {
			ct.array = true
		} else if slices.Contains(castTypeTail[first], next) {
			words = append(words, next)
		} else {
			break
		}
		i++
	}
	ct.name = strings.Join(words, " ")
	if a, ok := typeAliases[ct.name]; ok {
		ct.name = a
	}
	if ct.name == "character" && ct.mod == "" {
		ct.mod = "(1)"
	}
	return ct, i
}

// String renders the type as one token.
func (c castType) String() string {
	s := c.name + c.mod
	if c.array {
		s += "[]"
	}
	return s
}

// isConstant reports whether t is a constant: a string, a number with or
// without a sign, NULL, TRUE or FALSE, an array of constants, or one of these in
// parentheses.
func isConstant(t []sqlTok) bool {
	t = stripWrap(t)
	if len(t) == 1 {
		return t[0].lit || isNumber(t[0]) || slices.Contains([]string{"null", "true", "false"}, t[0].s)
	}
	if isSignedNumber(t) {
		return true
	}
	if len(t) < 3 || t[0].lit || t[0].s != "array" || t[1].s != "[" || t[len(t)-1].lit || t[len(t)-1].s != "]" {
		return false
	}
	return !slices.ContainsFunc(splitTopComma(t[2:len(t)-1]), func(item []sqlTok) bool { return !isConstant(item) })
}

// castOperand returns the operand of a cast that follows t: t's last token, or
// what its closing parenthesis or array bracket encloses, with the opening one
// and the name of a function called.
func castOperand(t []sqlTok) []sqlTok {
	n := len(t)
	if n == 0 || t[n-1].lit || t[n-1].s != ")" && t[n-1].s != "]" {
		return t[max(0, n-1):]
	}
	depth := 0
	for i := n - 1; i >= 0; i-- {
		if t[i].lit {
			continue
		}
		switch t[i].s {
		case ")", "]":
			depth++
		case "(", "[":
			depth--
		}
		if depth == 0 {
			if i > 0 && (isCallee(t[i-1]) || t[i].s == "[" && !t[i-1].lit && t[i-1].s == "array") {
				i--
			}
			return t[i:]
		}
	}
	return t
}

// isCallee reports whether a parenthesis after k opens an argument list: k is a
// name, quoted or not, and no keyword of the expression's structure.
func isCallee(k sqlTok) bool {
	if k.lit || k.s == "" {
		return false
	}
	return k.s[0] == '"' || isWordByte(k.s[0]) && !slices.Contains(structuralWords, k.s)
}

func isNumber(k sqlTok) bool {
	return !k.lit && k.s != "" && (isDigit(k.s[0]) || len(k.s) > 1 && k.s[0] == '.' && isDigit(k.s[1]))
}

// quotedNumber returns the tokens of the number a string literal holds ('-1'
// gives -, 1), or false when it holds something else.
func quotedNumber(lit string) ([]sqlTok, bool) {
	v := strings.TrimSuffix(strings.TrimPrefix(lit, "'"), "'")
	sign := ""
	if strings.HasPrefix(v, "-") || strings.HasPrefix(v, "+") {
		sign, v = v[:1], v[1:]
	}
	if v == "" || !isDigit(v[0]) && v[0] != '.' {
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
	return len(t) == 2 && !t[0].lit && (t[0].s == "-" || t[0].s == "+") && isNumber(t[1])
}

// rewriteTokens drops the casts a catalog adds (see canonicalSQL) and maps
// operator spellings to one form.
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
			var typ castType
			typ, i = parseCastType(t, i+1)
			switch {
			case isConstant(castOperand(out)):
				if n := len(out); out[n-1].lit && numericTypes[typ.name] {
					if num, ok := quotedNumber(out[n-1].s); ok { // '-1'::integer
						out = append(out[:n-1], num...)
					}
				}
			case typ.mod == "" && slices.Contains(wideningTypes, typ.name):
			default:
				out = append(out, sqlTok{s: "::"}, sqlTok{s: typ.String()})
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

// expandIn expands lhs [NOT] IN rest, where rest must be one parenthesized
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
	bounds := splitTop(rest, "and")
	if len(bounds) != 2 || len(bounds[0]) == 0 || len(bounds[1]) == 0 {
		return nil, false
	}
	lo, hi := bounds[0], bounds[1]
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

// canonAtom renders an expression with no top-level AND/OR. A parenthesized
// group that is not a function's argument list is canonicalized recursively and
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
		switch {
		case i > 0 && isCallee(t[i-1]):
			args := splitTopComma(inner)
			parts := make([]string, len(args))
			for k, a := range args {
				parts[k] = canonExpr(a)
			}
			b.WriteString("(" + strings.Join(parts, ", ") + ")") // no space: a call's argument list
		case isUnit(stripWrap(inner)):
			write(canonExpr(inner))
		default:
			write("(" + canonExpr(inner) + ")")
		}
		i = end
	}
	return b.String()
}

// isUnit reports whether t reads the same with and without parentheses around
// it: a single token, a signed number or a function call.
func isUnit(t []sqlTok) bool {
	return len(t) == 1 || isSignedNumber(t) || len(t) > 2 && isCallee(t[0]) && !t[1].lit && t[1].s == "(" && closing(t, 1) == len(t)-1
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
