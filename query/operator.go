package query

import "liteorm.org/dialect"

// OperatorPredicate builds the predicate `col op ?` binding v. It is the seam a
// backend package uses to offer a dialect-specific operator as a typed
// predicate (the SQLite backend's Regexp, for example); applications use the
// Column operators and those backend predicates instead. op is emitted verbatim
// between the quoted column and the placeholder, so it must be a fixed operator
// the calling package chooses, never input. When feat is non-zero the predicate
// requires that dialect Feature: on a dialect without it the query fails when it
// is built, as Match does without FeatMatch. The column is validated against the
// model unless it is Unvalidated.
func OperatorPredicate[V any](col Column[V], op string, v V, feat dialect.Feature) Predicate {
	p := col.cmp(op, v)
	p.feat = feat
	return p
}
