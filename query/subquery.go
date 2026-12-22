package query

import (
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// Subquery is a SELECT nested in another statement: the body of a predicate
// (InQuery, NotInQuery), a CTE (WithCTE, WithRecursiveCTE), a derived table
// (FromSubquery, JoinSub, JoinLateral) or a scalar subquery (ScalarSubquery).
// Any *SelectBuilder[T] satisfies it, whatever its row type T; build it like a
// normal query and (for IN or a scalar) use Project to select the single
// column. Its bind parameters are numbered with the enclosing statement's in
// one pass. The subquery is built for the outer query's dialect before the
// outer query renders, so any error in it (an unknown column, a clause the
// dialect lacks) surfaces from the outer query's terminal before any SQL runs.
type Subquery interface {
	fragment(d dialect.Dialect) (string, []any, error)
	resolved() (sqlgen.Select, error)
	validateColumns() error
	featUnion() dialect.Feature
}

// qmarkDialect wraps a dialect so bind parameters render as "?" instead of the
// dialect's native placeholder. A subquery renders through it; the enclosing
// query then renumbers every "?" (its own and the subquery's) in one pass, so
// Postgres still gets $1,$2,… in order.
type qmarkDialect struct{ dialect.Dialect }

func (qmarkDialect) AppendPlaceholder(b []byte, _ int) []byte { return append(b, '?') }

// InQuery renders `col IN (subquery)`; the subquery must Project one column.
func (c Column[V]) InQuery(sub Subquery) Predicate { return c.inSub("IN", sub) }

// NotInQuery renders `col NOT IN (subquery)`.
func (c Column[V]) NotInQuery(sub Subquery) Predicate { return c.inSub("NOT IN", sub) }

func (c Column[V]) inSub(op string, sub Subquery) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			f, a, _ := sub.fragment(d) // a build error fails the query first, via subs
			return c.sql(d) + " " + op + " (" + f + ")", a
		},
		cols: c.validated(),
		feat: sub.featUnion(),
		err:  sub.validateColumns(),
		subs: []Subquery{sub},
	}
}

// Exists renders an `EXISTS (subquery)` predicate (use it inside Filter). It is
// distinct from the SelectBuilder.Exists terminal, which executes the query and
// returns a bool. The subquery typically correlates to the outer query via a raw
// Where, e.g.
//
//	query.Select[User](db).Filter(query.Exists(
//	    query.Select[Order](db).Project("1").Where("orders.user_id = users.id")))
func Exists[T any](sub *SelectBuilder[T]) Predicate { return existsPred("EXISTS", sub) }

// NotExists renders `NOT EXISTS (subquery)`.
func NotExists[T any](sub *SelectBuilder[T]) Predicate { return existsPred("NOT EXISTS", sub) }

func existsPred(op string, sub Subquery) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			f, a, _ := sub.fragment(d) // a build error fails the query first, via subs
			return op + " (" + f + ")", a
		},
		feat: sub.featUnion(),
		err:  sub.validateColumns(),
		subs: []Subquery{sub},
	}
}

// buildSubqueries builds each subquery for d and returns the first error, so a
// subquery that can't be built (an unknown column in its ordering, a clause the
// dialect lacks) fails the enclosing query with its own error instead of
// rendering as an empty fragment.
func buildSubqueries(subs []Subquery, d dialect.Dialect) error {
	for _, s := range subs {
		if _, _, err := s.fragment(d); err != nil {
			return err
		}
	}
	return nil
}
