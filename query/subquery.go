package query

import "liteorm.org/dialect"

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
	// base returns the builder without its row type.
	base() *selectCore
}

// InQuery renders `col IN (subquery)`; the subquery must Project one column.
func (c Column[V]) InQuery(sub Subquery) Predicate { return c.inSub("IN", sub) }

// NotInQuery renders `col NOT IN (subquery)`.
func (c Column[V]) NotInQuery(sub Subquery) Predicate { return c.inSub("NOT IN", sub) }

func (c Column[V]) inSub(op string, sub Subquery) Predicate { return c.colRef.inSub(op, sub.base()) }

func (c colRef) inSub(op string, sub *selectCore) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			f, a, _ := sub.fragment(d) // a build error fails the query first, via parts
			return c.sql(d) + " " + op + " (" + f + ")", a
		},
		cols:  c.validated(),
		feat:  sub.featUnion(),
		err:   sub.validateColumns(),
		parts: []fragmenter{sub},
	}
}

// Exists renders an `EXISTS (subquery)` predicate (use it inside Filter). It is
// distinct from the SelectBuilder.Exists terminal, which executes the query and
// returns a bool. The subquery typically correlates to the outer query via a raw
// Where, e.g.
//
//	query.Select[User](db).Filter(query.Exists(
//	    query.Select[Order](db).Project("1").Where("orders.user_id = users.id")))
func Exists[T any](sub *SelectBuilder[T]) Predicate { return existsPred("EXISTS", &sub.core) }

// NotExists renders `NOT EXISTS (subquery)`.
func NotExists[T any](sub *SelectBuilder[T]) Predicate { return existsPred("NOT EXISTS", &sub.core) }

func existsPred(op string, sub *selectCore) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			f, a, _ := sub.fragment(d) // a build error fails the query first, via parts
			return op + " (" + f + ")", a
		},
		feat:  sub.featUnion(),
		err:   sub.validateColumns(),
		parts: []fragmenter{sub},
	}
}

// buildParts builds each part for d and returns the first error, so a subquery
// that can't be built (an unknown column in its ordering, a clause the
// dialect lacks) fails the enclosing query with its own error instead of
// rendering as an empty fragment.
func buildParts(parts []fragmenter, d dialect.Dialect) error {
	for _, s := range parts {
		if _, _, err := s.fragment(d); err != nil {
			return err
		}
	}
	return nil
}
