package query

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// RawPredicate is a condition written in SQL, for what the typed operators can't
// say. It goes wherever a typed predicate goes: into Or, And and Not, into the Filter
// of a select, an update, a delete and a repository, and into a variable that several
// of them share.
//
//	recent := query.Or(
//		query.Col[bool]("active").Eq(true),
//		query.RawPredicate("rotated_at > now() - ? * interval '1 second'", 90),
//	)
//
// sql is a condition as Where takes it. It has a "?" for each of args, an operator
// that has a ? is written "??", and a slice after an IN becomes one parameter per
// element. The predicate puts it in parentheses, so an OR inside it stays inside.
//
// A column among args is written into the condition as its name instead of being bound:
//
//	query.RawPredicate("? < now() - ?::interval", createdAt, 24*time.Hour)
//
// It is checked against the model, quoted, and qualified with the table of the query when
// that has a join. Another table's column says so with Column.Of. A column that is named in
// sql itself is sent as it is.
//
// A blank sql, or one with more or fewer "?" than args, is an error of the statement
// that uses the predicate.
func RawPredicate(sql string, args ...any) Predicate {
	c := &rawText{from: "RawPredicate", what: "condition", sql: sql, args: slices.Clone(args)}
	p := Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			s, a, _ := c.fragment(d) // an error fails the query first, via parts
			return "(" + s + ")", a
		},
		parts: []fragmenter{c},
		cols:  columnsIn(c.args),
	}
	if strings.TrimSpace(sql) == "" {
		p.err = errors.New("query: RawPredicate without SQL")
	}
	if len(args) > 0 { // without a list, the value is taken to depend on the row
		p.truth = c.truth
	}
	return p
}

// rawText is the text and the arguments of a RawPredicate or a RawExpr.
type rawText struct {
	from, what string // the function it was given to and what an error calls it
	sql        string
	args       []any
}

// fragment renders the text with "?" markers, its lists written out.
func (c *rawText) fragment(d dialect.Dialect) (string, []any, error) {
	// The markers are counted before the columns take theirs.
	if _, _, err := sqlgen.RenderMarkers(sqlgen.MarkerDialect{Dialect: d}, c.sql, c.args); err != nil {
		return "", nil, fmt.Errorf("query: %s(%q): %w", c.from, c.sql, err)
	}
	e, err := nameArgsOf(d, sqlgen.Expr{SQL: c.sql, Args: c.args}, c.what)
	if err != nil {
		return "", nil, err
	}
	s, a := sqlgen.ExpandLists(d, e.SQL, e.Args)
	return sqlgen.CloseComment(d, s), slices.Clone(a), nil
}

// truth tells the conditions that are the same for every row: a column IN, or NOT IN,
// an empty list. Any other text is taken to depend on the row, 1 = 1 included.
func (c *rawText) truth(d dialect.Dialect) truth {
	e, err := nameArgs(d, sqlgen.Expr{SQL: c.sql, Args: c.args, Raw: true})
	if err != nil {
		return truthDepends // an error of the statement, via fragment
	}
	switch not, ok := e.EmptyList(d); {
	case !ok:
		return truthDepends
	case not:
		return truthAlways
	}
	return truthNever
}
