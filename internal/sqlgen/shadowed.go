package sqlgen

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
)

// AliasShadowing works around a bug of MySQL (seen in 8.4 and 9.7, not in MariaDB) that makes
// a query sort, group or number its rows by the wrong column, without an error. It returns s
// with an alias on the items of its select list that cause it, and the names that those columns
// of the result have without it, by alias. names is nil for an s that needs none.
//
// The bug takes three things: a table joined with a derived table, common table expression or
// view that reads the same table under the same name, a column of that in the select list, and
// an ORDER BY, GROUP BY or OVER with the table's own column of the name that the item has:
//
//	SELECT other.rank FROM t JOIN (SELECT * FROM t) AS other ON other.id = t.next
//	ORDER BY t.rank LIMIT 3
//
// MySQL merges the derived table into the query, so that both columns are t.rank to it. It
// then looks for the t.rank of the ORDER BY in the select list, by the names of table and
// column, finds other.rank and sorts by that. The limit so keeps the wrong rows, and a GROUP
// BY makes the wrong groups. Under an alias that nothing else has, the item isn't found:
//
//	SELECT other.rank AS _c1 FROM …
//
// AS rank does not help, since it is the name of the item that counts, nor do parentheses or a
// comment around the column. An item that is more than a column, such as MAX(other.rank),
// doesn't have the problem, whatever it is called.
//
// Only a query with all of this gets an alias, so that the SQL of any other stays as it is:
//
//   - The dialect has dialect.FeatSelectItemShadowsColumn.
//   - It joins something, and reads a subquery or has a WITH. A view can't be told from a
//     table here, so a join with one is still open to the bug.
//   - An ORDER BY, GROUP BY or OVER names a column of another source that is called as the
//     item is. When the ORDER BY or GROUP BY also has that name without a table, it can mean
//     the item, which then keeps it.
//
// A compound query is left alone: its ORDER BY can only name its result columns.
func (s Select) AliasShadowing(d dialect.Dialect) (_ Select, names map[string]string) {
	if !d.Features().Has(dialect.FeatSelectItemShadowsColumn) || len(s.Joins) == 0 || len(s.Union) > 0 || !s.readsSubquery() {
		return s, nil
	}
	items := s.itemTexts(d)
	clauses := slices.Concat(s.OrderBy, s.GroupBy)
	for i, item := range items {
		m := plainItem.FindStringSubmatch(plainComment.ReplaceAllString(item, " "))
		if m == nil {
			continue
		}
		table, column, own := m[1], m[2], m[3]
		name := unquoted(cmp.Or(own, column))
		others := slices.Concat(clauses, items[:i], items[i+1:]) // an item can have an OVER
		if !slices.ContainsFunc(others, func(t string) bool { return namesOther(t, unquoted(table), name) }) ||
			slices.ContainsFunc(clauses, func(t string) bool { return namesAlone(t, name) }) {
			continue
		}
		if names == nil {
			names = map[string]string{}
			s.ProjectionExprs = s.itemExprs(items)
		}
		if own != "" {
			item = table + "." + column
		}
		alias := "_c" + strconv.Itoa(i+1)
		names[alias] = name
		s.ProjectionExprs[i].SQL = item + " AS " + string(d.QuoteIdent(nil, alias))
	}
	return s, names
}

const mysqlIdent = "(?:[\\pL_$][\\pL\\pN_$]*|`(?:[^`]|``)+`)"

var (
	subselect = regexp.MustCompile(`(?i)\(\s*(?:SELECT|WITH)\b`)
	// plainComment matches a comment that isn't SQL to MySQL, as one that begins with /*! is.
	plainComment = regexp.MustCompile(`/\*(?:[^*!]|\*+[^*/])(?:[^*]|\*+[^*/])*\*+/|/\*\*+/|--\s[^\n]*\n|#[^\n]*\n`)
	stringText   = regexp.MustCompile(`'(?:[^'\\]|\\.|'')*'|"(?:[^"\\]|\\.|"")*"`)
	// plainItem matches a select item that is a column with its table, and maybe an alias.
	plainItem = regexp.MustCompile(`^[\s(]*(` + mysqlIdent + `)\s*\.\s*(` + mysqlIdent + `)[\s)]*(?:\s(?:(?i:AS)\s+)?(` + mysqlIdent + `)\s*)?$`)
	// tableColumn matches a column with its table, and maybe the database of that.
	tableColumn = regexp.MustCompile(`(?:` + mysqlIdent + `\s*\.\s*)?(` + mysqlIdent + `)\s*\.\s*(` + mysqlIdent + `)`)
	anyIdent    = regexp.MustCompile(mysqlIdent)
)

// onlyNames returns text without what can't be a name.
func onlyNames(text string) string {
	return stringText.ReplaceAllString(plainComment.ReplaceAllString(text, " "), " ")
}

// readsSubquery reports whether a derived table or common table expression can be among the
// sources of s.
func (s Select) readsSubquery() bool {
	return s.FromSubquery != nil || len(s.With) > 0 ||
		slices.ContainsFunc(s.Joins, func(j Expr) bool { return subselect.MatchString(j.SQL) })
}

// itemTexts returns the items of the select list of s, none for a *.
func (s Select) itemTexts(d dialect.Dialect) []string {
	var out []string
	switch {
	case len(s.ProjectionExprs) > 0:
		for _, e := range s.ProjectionExprs {
			out = append(out, e.SQL)
		}
	case len(s.Projection) > 0:
		out = slices.Clone(s.Projection)
	default:
		for _, c := range s.Columns {
			out = append(out, string(c.appendTo(nil, d)))
		}
	}
	return out
}

// itemExprs returns the select list of s, whose texts are items, as one that can be changed.
func (s Select) itemExprs(items []string) []Expr {
	if len(s.ProjectionExprs) > 0 {
		return slices.Clone(s.ProjectionExprs)
	}
	out := make([]Expr, len(items))
	for i, item := range items {
		out[i].SQL = item
	}
	return out
}

// namesOther reports whether text has a column called name of another table than table.
func namesOther(text, table, name string) bool {
	return slices.ContainsFunc(tableColumn.FindAllStringSubmatch(onlyNames(text), -1), func(m []string) bool {
		return strings.EqualFold(unquoted(m[2]), name) && unquoted(m[1]) != table
	})
}

// namesAlone reports whether text has name without a table before it.
func namesAlone(text, name string) bool {
	rest := tableColumn.ReplaceAllString(onlyNames(text), " ")
	return slices.ContainsFunc(anyIdent.FindAllString(rest, -1), func(id string) bool { return strings.EqualFold(unquoted(id), name) })
}

// unquoted returns the name that ident, bare or in backquotes, stands for.
func unquoted(ident string) string {
	if strings.HasPrefix(ident, "`") {
		return strings.ReplaceAll(ident[1:len(ident)-1], "``", "`")
	}
	return ident
}
