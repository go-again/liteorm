package query

import "liteorm.org/dialect"

// Match builds a SQLite MATCH predicate — `col MATCH ?` — for full-text (FTS5),
// spellfix1, and sqlite-vec virtual tables, composable inside Filter / And / Or
// alongside ordinary column predicates. It is gated on dialect.FeatMatch: on a
// non-SQLite backend the query fails loudly at build time rather than emitting
// unsupported SQL. (Postgres and MySQL full-text use different operators; their
// predicates belong under their own dialects.)
//
// The column of a virtual table that the model doesn't declare, such as the hidden one named
// as the table, needs Unvalidated.
//
//	hit, err := orm.NewRepo[Vocab](db).
//	    Filter(query.Match(query.Col[string]("word"), term), query.Col[int]("scope").Le(2)).
//	    OrderBy(query.Asc(query.Col[int]("distance"))).
//	    First(ctx)
func Match(col Column[string], q string) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			return col.ref.sql(d) + " MATCH ?", []any{q}
		},
		cols: col.ref.validated(),
		feat: dialect.FeatMatch,
	}
}
