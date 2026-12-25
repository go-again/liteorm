package query

import (
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// WithCTE prepends a common table expression named `name` whose body is sub;
// reference it as the FROM source with From(name). sub may have a different row
// type than the enclosing query. Gated by FeatCTE.
func (b *SelectBuilder[T]) WithCTE(name string, sub Subquery) *SelectBuilder[T] {
	return b.with(name, sub, false)
}

// WithRecursiveCTE prepends a recursive CTE (the body's recursive arm refers
// back to `name`, typically via a raw Join). It marks the whole WITH as
// RECURSIVE.
func (b *SelectBuilder[T]) WithRecursiveCTE(name string, sub Subquery) *SelectBuilder[T] {
	return b.with(name, sub, true)
}

func (b *SelectBuilder[T]) with(name string, sub Subquery, recursive bool) *SelectBuilder[T] {
	sel, err := sub.resolved()
	if err != nil {
		if b.buildErr == nil {
			b.buildErr = err
		}
		return b
	}
	b.requiredFeat |= dialect.FeatCTE | sub.featUnion()
	b.sel.With = append(b.sel.With, sqlgen.CTE{Name: name, Recursive: recursive, Select: sel})
	return b
}

// From overrides the FROM source to `name` — typically a CTE defined with
// WithCTE/WithRecursiveCTE, but it also works as a plain table-name override. The
// selected columns are re-qualified to `name` (unless a raw Project is set).
func (b *SelectBuilder[T]) From(name string) *SelectBuilder[T] {
	b.sel.Table = name
	b.sel.FromSubquery = nil
	if len(b.sel.Projection) == 0 {
		b.sel.Columns = columnsOf[T](name)
	}
	return b
}

// FromSubquery starts a SELECT whose FROM is the derived table (sub) AS alias. T is
// the row shape the subquery produces; its columns are qualified by alias. Derived
// tables are universally supported, so this is not feature-gated.
func FromSubquery[T any](sess liteorm.Session, alias string, sub Subquery) *SelectBuilder[T] {
	b := &SelectBuilder[T]{sess: sess, buildErr: scan.ModelError[T](sess.Dialect())}
	if b.buildErr != nil {
		return b
	}
	sel, err := sub.resolved()
	if err != nil {
		b.buildErr = err
		return b
	}
	b.requiredFeat |= sub.featUnion()
	b.sel.FromSubquery = &sel
	b.sel.FromAlias = alias
	b.sel.Columns = columnsOf[T](alias)
	return b
}

// JoinSub joins a subquery as a derived table: `<kind> (sub) AS alias ON <on>`.
// on is raw SQL (it spans tables) that may carry "?" markers bound by args; a
// CrossJoin takes none and renders no ON. A kind outside the JoinKind
// constants, or an ON condition that does not fit the kind, is a build error.
func (b *SelectBuilder[T]) JoinSub(kind JoinKind, alias string, sub Subquery, on string, args ...any) *SelectBuilder[T] {
	return b.joinSub(kind, alias, sub, on, false, args)
}

// JoinLateral is JoinSub with the LATERAL keyword, so the subquery may reference
// columns of earlier FROM items. Postgres only (gated by FeatLateral).
func (b *SelectBuilder[T]) JoinLateral(kind JoinKind, alias string, sub Subquery, on string, args ...any) *SelectBuilder[T] {
	b.requiredFeat |= dialect.FeatLateral
	return b.joinSub(kind, alias, sub, on, true, args)
}

func (b *SelectBuilder[T]) joinSub(kind JoinKind, alias string, sub Subquery, on string, lateral bool, args []any) *SelectBuilder[T] {
	feat, err := kind.check(on, len(args))
	if err != nil {
		if b.buildErr == nil {
			b.buildErr = err
		}
		return b
	}
	d := b.sess.Dialect()
	frag, subArgs, err := sub.fragment(d)
	if err != nil {
		if b.buildErr == nil {
			b.buildErr = err
		}
		return b
	}
	b.requiredFeat |= feat | sub.featUnion()
	clause := string(kind) + " "
	if lateral {
		clause += "LATERAL "
	}
	clause += "(" + frag + ") AS " + string(d.QuoteIdent(nil, alias))
	if on != "" {
		on, args = sqlgen.ExpandLists(d, on, args)
		clause += " ON " + sqlgen.CloseComment(d, on)
	}
	b.sel.Joins = append(b.sel.Joins, sqlgen.Expr{SQL: clause, Args: slices.Concat(subArgs, args)})
	return b
}
