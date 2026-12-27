package sqlgen

import (
	"fmt"
	"iter"
	"slices"
	"strings"

	"liteorm.org/dialect"
)

// WritesItsSource says that an UPDATE of a table whose FROM has the same table under an alias
// writes the rows of that source, where the other databases join them with the rows to write.
func (mssqlDialect) WritesItsSource() bool { return true }

// checkUpdateSource returns an error when an UPDATE of table with the source from would write
// other rows on d than on the other databases (see mssqlDialect.WritesItsSource).
func checkUpdateSource(d dialect.Dialect, table, from string) error {
	if s, ok := d.(interface{ WritesItsSource() bool }); !ok || !s.WritesItsSource() {
		return nil
	}
	alias, found := "", false
	for name, as := range sourceTables(from, d.Features()) {
		switch {
		case strings.EqualFold(as, table):
			if strings.EqualFold(name, table) {
				return nil // under its own name it is the table to write, as T-SQL is written
			}
			return fmt.Errorf("liteorm: UPDATE %q cannot have the table %q under the name of the one to write on dialect %q", table, name, d.Name())
		case strings.EqualFold(name, table) && !found:
			alias, found = as, true
		}
	}
	if found {
		return fmt.Errorf("liteorm: UPDATE %[1]q cannot read its own table as %[2]q on dialect %[3]q, which would write the rows of %[2]q: put it in a subquery, (SELECT * FROM %[1]s) AS %[2]s", table, alias, d.Name())
	}
	return nil
}

// sourceTables yields the tables of from, the text of a FROM clause, without their schema and
// each with its alias, which is its name when it has none. It doesn't look in parentheses.
func sourceTables(from string, feats dialect.Feature) iter.Seq2[string, string] {
	var words []string // the names and characters outside parentheses
	var name []bool    // whether each is a name, which a keyword is too
	depth := 0
	for _, t := range lex(from, feats) {
		s := from[t.start:t.end]
		quoted := !t.word && len(s) > 1 && strings.IndexByte("\"`[", s[0]) >= 0
		switch {
		case s == "(":
			depth++
		case s == ")":
			depth--
			continue
		case quoted:
			s = s[1 : len(s)-1]
		}
		if depth == 0 || depth == 1 && s == "(" {
			words, name = append(words, s), append(name, t.word || quoted)
		}
	}
	is := func(i int, among ...string) bool {
		return i < len(words) && slices.ContainsFunc(among, func(w string) bool { return strings.EqualFold(w, words[i]) })
	}
	return func(yield func(name, alias string) bool) {
		starts := true // a table can start here
		for i := 0; i < len(words); i++ {
			if !starts || !name[i] {
				starts = is(i, ",", "JOIN", "APPLY")
				continue
			}
			starts = false
			for i+2 < len(words) && words[i+1] == "." && name[i+2] {
				i += 2
			}
			table, alias, next := words[i], words[i], i+1
			as := is(next, "AS")
			if as {
				next++
			}
			if next < len(words) && name[next] && (as || !is(next, afterTable...)) {
				alias, i = words[next], next
			}
			if !yield(table, alias) {
				return
			}
		}
	}
}

// afterTable are the words that can follow a table without an alias.
var afterTable = []string{"JOIN", "INNER", "LEFT", "RIGHT", "FULL", "CROSS", "OUTER", "ON", "WITH", "TABLESAMPLE", "PIVOT", "UNPIVOT", "FOR"}
