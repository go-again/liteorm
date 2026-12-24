package mssql

import "strings"

// comparedParams returns the parameters of query, in lower case and without the @,
// that are compared, or passed to a function in a select list, rather than
// assigned to a column: those of a WHERE, ON, HAVING, WHEN, IF or WHILE condition,
// and of a SELECT that is not the source of an INSERT or a MERGE. A parameter used
// both ways counts as compared.
//
// It reads keywords, not grammar: it knows which clause a parameter is in, not
// what it is compared with. It is for SQL a caller wrote: an argument of a
// statement the builders render carries its role.
func comparedParams(query string) map[string]bool {
	params := map[string]bool{}
	// A parenthesis or a CASE opened inside a clause returns to that clause when
	// it ends.
	type outer struct {
		paren    bool
		compared bool
	}
	var open []outer
	compared := false // the clause at this point compares its parameters
	writes := false   // the statement is an INSERT or a MERGE
	for i := 0; i < len(query); {
		if n := skipLen(query[i:]); n > 0 {
			i += n
			continue
		}
		switch c := query[i]; {
		case c == '(':
			open = append(open, outer{paren: true, compared: compared})
		case c == ')':
			for len(open) > 0 {
				last := open[len(open)-1]
				open = open[:len(open)-1]
				if last.paren {
					compared = last.compared
					break
				}
			}
		case c == ';':
			compared, writes, open = false, false, nil
		case identByte(c):
			start := i
			for i < len(query) && identByte(query[i]) {
				i++
			}
			word := query[start:i]
			if word[0] == '@' {
				if compared {
					params[strings.ToLower(word[1:])] = true
				}
				continue
			}
			switch strings.ToUpper(word) {
			case "WHERE", "ON", "HAVING", "WHEN", "IF", "WHILE":
				compared = true
			case "INSERT", "MERGE":
				compared, writes = false, true
			case "SELECT":
				compared = !writes
			case "VALUES", "SET", "UPDATE", "DELETE", "EXEC", "EXECUTE":
				compared = false
			case "CASE":
				open = append(open, outer{compared: compared})
			case "THEN", "ELSE":
				// The result of a CASE belongs to the clause the CASE is in; the THEN of
				// a MERGE starts an action.
				compared = false
				if n := len(open); n > 0 && !open[n-1].paren {
					compared = open[n-1].compared
				}
			case "END":
				if n := len(open); n > 0 && !open[n-1].paren {
					compared = open[n-1].compared
					open = open[:n-1]
				}
			}
			continue
		}
		i++
	}
	return params
}

// identByte reports whether c can be part of a T-SQL word: a keyword, a name or a
// parameter.
func identByte(c byte) bool {
	return c == '_' || c == '@' || c == '#' || c == '$' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}

// skipLen returns the length of the string literal, quoted identifier or comment s
// starts with, 0 when it starts with none. One left open runs to the end of s.
func skipLen(s string) int {
	closing := byte(0)
	switch {
	case s[0] == '\'', s[0] == '"':
		closing = s[0]
	case s[0] == '[':
		closing = ']'
	case strings.HasPrefix(s, "--"):
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return i + 1
		}
		return len(s)
	case strings.HasPrefix(s, "/*"):
		return commentLen(s)
	default:
		return 0
	}
	for i := 1; i < len(s); i++ {
		if s[i] != closing {
			continue
		}
		if i+1 == len(s) || s[i+1] != closing {
			return i + 1
		}
		i++ // written twice, it stands for itself
	}
	return len(s)
}

// commentLen returns the length of the block comment s starts with. T-SQL block
// comments nest.
func commentLen(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "/*"):
			depth++
			i++
		case strings.HasPrefix(s[i:], "*/"):
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}
