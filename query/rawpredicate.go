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
// element. The predicate puts it in parentheses, so an OR inside it stays inside. The
// columns it names are not checked against the model.
//
// A blank sql, or one with more or fewer "?" than args, is an error of the statement
// that uses the predicate.
func RawPredicate(sql string, args ...any) Predicate {
	c := &rawCondition{sql: sql, args: slices.Clone(args)}
	p := Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			s, a, _ := c.fragment(d) // an error fails the query first, via parts
			return "(" + s + ")", a
		},
		parts: []fragmenter{c},
	}
	if strings.TrimSpace(sql) == "" {
		p.err = errors.New("query: RawPredicate without SQL")
	}
	if len(args) > 0 { // without a list, the value is taken to depend on the row
		p.truth = c.truth
	}
	return p
}

// rawCondition is the text and the arguments of a RawPredicate.
type rawCondition struct {
	sql  string
	args []any
}

// fragment renders the condition with "?" markers, its lists written out.
func (c *rawCondition) fragment(d dialect.Dialect) (string, []any, error) {
	s, a, err := sqlgen.RenderMarkers(sqlgen.MarkerDialect{Dialect: d}, c.sql, c.args)
	if err != nil {
		return "", nil, fmt.Errorf("query: RawPredicate(%q): %w", c.sql, err)
	}
	return sqlgen.CloseComment(d, s), slices.Clone(a), nil
}

// truth tells the conditions that are the same for every row: a column IN, or NOT IN,
// an empty list. Any other text is taken to depend on the row, 1 = 1 included.
func (c *rawCondition) truth(d dialect.Dialect) truth {
	switch not, ok := (sqlgen.Expr{SQL: c.sql, Args: c.args, Raw: true}).EmptyList(d); {
	case !ok:
		return truthDepends
	case not:
		return truthAlways
	}
	return truthNever
}
