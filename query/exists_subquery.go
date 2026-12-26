package query

import "liteorm.org/dialect"

// ExistsSubquery projects a correlated EXISTS subquery as a 0/1 result column —
// CASE WHEN EXISTS (<sub>) THEN 1 ELSE 0 END AS "alias" — for use in Into
// alongside Name/Column.Expr items, scanning into a bool. The CASE wrapper (rather
// than a bare EXISTS) is what makes it valid on all four backends, including SQL
// Server, where EXISTS may not appear in a SELECT list. The subquery correlates to
// the outer row with EqCol (or a raw Where):
//
//	hasComment := query.ExistsSubquery("has_comment",
//	    query.Select[Comment](db).Filter(
//	        query.Col[int64]("post_id").EqCol(query.Col[int64]("id").Of("posts"))))
//	rows, _ := query.Into[Post, row](ctx, query.Select[Post](db),
//	    query.Name("id"), query.Name("title"), hasComment)
//
// The subquery validates its own columns; it is not validated against the outer
// model. It is built for the outer query's dialect before that query runs, so
// an error in it (an unknown column, a clause or operator the dialect lacks)
// fails the outer query.
func ExistsSubquery[T any](alias string, sub *SelectBuilder[T]) Expr {
	return existsExpr(alias, &sub.core)
}

func existsExpr(alias string, sub *selectCore) Expr {
	return Expr{
		err: sub.validateColumns(),
		render: func(d dialect.Dialect) (string, []any) {
			frag, args, _ := sub.fragment(d) // a build error fails the query first, via parts
			return "CASE WHEN EXISTS (" + frag + ") THEN 1 ELSE 0 END AS " + quoteCol(d, alias), args
		},
		parts: []fragmenter{sub},
	}
}
