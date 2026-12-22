package migrate

// The leaf lexing rules shared by the statement splitter (split.go), which
// walks a body as runes, and the line scanner (source.go), which walks a line
// as bytes. Every character these rules test is ASCII, so a rule gives the same
// answer on either view of the same text.

// isWordRune reports whether c can be part of an unquoted SQL word.
func isWordRune[E byte | rune](c E) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// isSpace reports whether c is whitespace between SQL tokens.
func isSpace[E byte | rune](c E) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// dollarTag returns the length of the opening Postgres dollar-quote tag ("$$"
// or "$name$") at s[i], or 0 when none opens there. As in Postgres, a '$' that
// continues an identifier (t$x$1) or a positional parameter ($1) does not open
// one, and a tag does not start with a digit.
func dollarTag[E byte | rune](s []E, i int) int {
	if i > 0 && (isWordRune(s[i-1]) || s[i-1] == '$') {
		return 0
	}
	j := i + 1
	if j < len(s) && s[j] >= '0' && s[j] <= '9' {
		return 0
	}
	for j < len(s) && isWordRune(s[j]) {
		j++
	}
	if j < len(s) && s[j] == '$' {
		return j + 1 - i
	}
	return 0
}
