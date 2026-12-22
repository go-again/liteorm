package sqlite

import (
	"gosqlite.org/ext/regexp"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

// Regexp is the predicate that col matches the RE2 regular expression pattern,
// composable in Filter, And, Or and Not like any column predicate. When pattern
// is left-anchored ("^…") it also requires the GLOB prefix the pattern implies,
// so SQLite can range-scan an index on col and run REGEXP only on the rows in
// that range; an unanchored pattern is a plain REGEXP filter:
//
//	docs, err := query.Select[Doc](db).
//	    Filter(sqlite.Regexp(query.Col[string]("title"), `^Intro to .* with Go$`)).
//	    All(ctx)
//
// The REGEXP operator must be registered on the connection: blank-import
// gosqlite.org/ext/regexp/auto once, which registers it on every connection
// gosqlite opens. The predicate requires dialect.FeatRegexp, so a query on
// another backend fails when it is built.
func Regexp(col query.Column[string], pattern string) query.Predicate {
	re := query.OperatorPredicate(col, "REGEXP", pattern, dialect.FeatRegexp)
	prefix := regexp.GlobPrefix(pattern)
	if prefix == "" || prefix == "*" { // unanchored, or no usable literal prefix
		return re
	}
	return query.And(query.OperatorPredicate(col, "GLOB", prefix, dialect.FeatRegexp), re)
}
