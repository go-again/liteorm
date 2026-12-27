package query

import (
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// WithCTE prepends a common table expression named `name` whose body is sub;
// reference it as the FROM source with From(name). sub may have a different row
// type than the enclosing query. The CTEs of sub itself go before it, in the same WITH, so
// their names must differ from the others. Gated by FeatCTE.
func (b *SelectBuilder[T]) WithCTE(name string, sub Subquery) *SelectBuilder[T] {
	b.core.with(name, sub, false)
	return b
}

// WithRecursiveCTE prepends a recursive CTE (the body's recursive arm refers
// back to `name`, typically via a raw Join). It marks the whole WITH as
// RECURSIVE.
func (b *SelectBuilder[T]) WithRecursiveCTE(name string, sub Subquery) *SelectBuilder[T] {
	b.core.with(name, sub, true)
	return b
}

func (b *selectCore) with(name string, sub Subquery, recursive bool) {
	in := sub.base()
	sel, err := in.resolvedOn(in.sess.Dialect())
	if err != nil {
		b.fail(err)
		return
	}
	b.requiredFeat |= dialect.FeatCTE | in.featUnion()
	b.takeWith(&sel)
	b.sel.With = append(slices.Clip(b.sel.With), sqlgen.CTE{Name: name, Recursive: recursive, Select: sel})
}

// takeWith moves the common table expressions of sel, which becomes a part of b, to b, since
// a statement has them at its beginning.
func (b *selectCore) takeWith(sel *sqlgen.Select) {
	if len(sel.With) > 0 {
		b.sel.With = slices.Concat(b.sel.With, sel.With)
		b.requiredFeat |= dialect.FeatCTE
		sel.With = nil
	}
}

// From overrides the FROM source to `name` — typically a CTE defined with
// WithCTE/WithRecursiveCTE, but it also works as a plain table-name override, as
// UpdateBuilder.Table and DeleteBuilder.Table are for writes. The
// selected columns are re-qualified to `name` (unless a raw Project is set). It is quoted as
// one name, so it holds no alias.
//
// A typed column qualified with T's own table, Col[int64]("id").Of("events"), is one of name
// then, in every clause and in the subqueries of a condition. It isn't where T's own table is
// read as well, by a join or by a query around this one: the column is that table's, as in
// SQL. Where a subquery has a From of its own for the same model, either could be meant, and
// the column is sent as it is, for the database to refuse. So it is in a query that is
// built into another one: a derived table, a common table expression, a lateral join and a
// further arm of a compound. Name the table itself there.
func (b *SelectBuilder[T]) From(name string) *SelectBuilder[T] {
	b.core.from(name)
	return b
}

func (b *selectCore) from(name string) {
	b.sel.Table = name
	b.sel.FromSubquery = nil
	if len(b.sel.Projection) == 0 {
		b.sel.Columns = columnsOf(b.model, name)
	}
}

// FromSubquery starts a SELECT whose FROM is the derived table (sub) AS alias. T is
// the row shape the subquery produces; its columns are qualified by alias. Derived
// tables are universally supported, so this is not feature-gated. The CTEs of sub become
// those of the SELECT.
func FromSubquery[T any](sess liteorm.Session, alias string, sub Subquery) *SelectBuilder[T] {
	b := new(SelectBuilder[T])
	b.core.startFrom(sess, reflect.TypeFor[T](), alias, sub.base())
	return b
}

// startFrom makes b a SELECT of rows of the model t from the derived table sub AS alias.
func (b *selectCore) startFrom(sess liteorm.Session, t reflect.Type, alias string, sub *selectCore) {
	b.sess, b.model = sess, t
	if b.buildErr = scan.ModelErrorOf(t, sess.Dialect()); b.buildErr != nil {
		return
	}
	sel, err := sub.resolvedOn(sub.sess.Dialect())
	if err != nil {
		b.buildErr = err
		return
	}
	b.requiredFeat |= sub.featUnion()
	b.takeWith(&sel)
	b.sel.FromSubquery = &sel
	b.sel.FromAlias = alias
	b.sel.Columns = columnsOf(t, alias)
}

// JoinSubquery joins a subquery as a derived table: `<kind> (sub) AS alias ON <on>`.
// on is raw SQL (it spans tables) that may carry "?" markers bound by args; a
// CrossJoin takes none and renders no ON. A kind outside the JoinKind
// constants, or an ON condition that does not fit the kind, is a build error.
func (b *SelectBuilder[T]) JoinSubquery(kind JoinKind, alias string, sub Subquery, on string, args ...any) *SelectBuilder[T] {
	b.core.joinSub(kind, alias, sub, on, false, args)
	return b
}

// JoinLateral is JoinSubquery with the LATERAL keyword, so the subquery may reference
// columns of earlier FROM items. Postgres only (gated by FeatLateral).
func (b *SelectBuilder[T]) JoinLateral(kind JoinKind, alias string, sub Subquery, on string, args ...any) *SelectBuilder[T] {
	b.core.joinSub(kind, alias, sub, on, true, args)
	return b
}

func (b *selectCore) joinSub(kind JoinKind, alias string, sub Subquery, on string, lateral bool, args []any) {
	if lateral {
		b.requiredFeat |= dialect.FeatLateral
	}
	feat, err := kind.check(on, len(args))
	if err != nil {
		b.fail(err)
		return
	}
	d, in := b.sess.Dialect(), sub.base()
	frag, subArgs, err := in.fragment(d)
	if err != nil {
		b.fail(err)
		return
	}
	b.requiredFeat |= feat | in.featUnion()
	b.outerJoined = b.outerJoined || kind.addsRows()
	clause := string(kind) + " "
	if lateral {
		clause += "LATERAL "
	}
	clause += "(" + frag + ") AS " + string(d.QuoteIdent(nil, alias))
	if on != "" {
		on, args = sqlgen.ExpandLists(d, on, args)
		clause += " ON " + sqlgen.CloseComment(d, on)
	}
	b.sel.Joins = append(slices.Clip(b.sel.Joins), sqlgen.Expr{SQL: clause, Args: slices.Concat(subArgs, args)})
}
