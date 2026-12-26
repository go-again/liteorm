package orm

import (
	"context"
	"reflect"
	"slices"

	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// Scope is a reusable, named transformer over the query builder — the unit
// teams package common filters in (ActiveOnly, OwnedBy(user), …) and pass to
// Repo.Scopes. It receives and returns the builder, so scopes compose by
// chaining.
type Scope[T any] func(*query.SelectBuilder[T]) *query.SelectBuilder[T]

// scopeKind classifies a read scope, so key lookups can apply a view's filters
// without its order or paging.
type scopeKind uint8

const (
	scopeFilter scopeKind = iota // Where, Filter, Scopes
	scopeOrder                   // OrderBy
	scopePage                    // Limit, Offset
)

// pageBound names the paging bound a Limit or Offset scope sets.
type pageBound uint8

const (
	pageNone   pageBound = iota // not a Limit or Offset scope
	pageLimit                   // Limit(n)
	pageOffset                  // Offset(n)
)

// readScope is one composed read scope and its kind. A Limit or Offset scope
// also records its bound and value, so FindInBatches can apply them once across
// its batches rather than to each batch.
type readScope[T any] struct {
	fn    Scope[T]
	kind  scopeKind
	bound pageBound
	n     int
}

// withScope returns a Repo view with sc appended to its read scopes. The slice is
// copied so sibling Repo views never alias each other's scope chain.
func (r *Repo[T]) withScope(kind scopeKind, sc Scope[T]) *Repo[T] {
	c := *r
	c.readScopes = append(slices.Clone(r.readScopes), readScope[T]{fn: sc, kind: kind})
	return &c
}

// Where returns a Repo view with a raw predicate fragment (with "?" placeholders) added
// to its conditions.
//
// The conditions of a view, which Filter and Scopes add to too, confine its reads and its
// writes by key: Update, Updates, Save, Delete, ForceDelete and Restore change a row only
// when it matches them, and return liteorm.ErrNoRows otherwise. A condition on the version
// that was read makes an update fail when the row has changed since:
//
//	read := doc.Version
//	doc.Version++
//	err := repo.Where("version = ?", read).Update(ctx, &doc)
//
// A write by key takes conditions only. On a view with an order, a limit, an offset, a
// join or another clause it is an error, before any hook runs.
//
// Create, CreateInBatches, CreateIfAbsent and CreateWithRelations don't look at the
// conditions. Upsert and UpsertInBatches, which could update a row outside them, are an
// error on a view that has any, except with DoNothing.
func (r *Repo[T]) Where(frag string, args ...any) *Repo[T] {
	return r.withScope(scopeFilter, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Where(frag, args...)
	})
}

// Filter returns a Repo view with typed predicates (query.Col[V]…) added to its
// conditions, which hold for reads and for writes by key (see Where).
func (r *Repo[T]) Filter(preds ...query.Predicate) *Repo[T] {
	return r.withScope(scopeFilter, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Filter(preds...)
	})
}

// OrderBy returns a Repo view with ORDER BY terms for its reads, in call order: a typed
// column with query.Asc or query.Desc (validated against the model and quoted by the
// dialect) or a raw fragment with query.OrderExpr (emitted verbatim). A typed
// term puts NULLs first ascending and last descending on every backend (see
// query.OrderTerm). Get and GetByKeys ignore the order, and a write by key refuses it
// (see Where).
func (r *Repo[T]) OrderBy(terms ...query.OrderTerm) *Repo[T] {
	return r.withScope(scopeOrder, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.OrderBy(terms...)
	})
}

// Limit caps the number of rows a read returns. Get, GetByKeys, FirstOrCreate and
// FirstOrInit ignore it, and a write by key refuses it (see Where).
func (r *Repo[T]) Limit(n int) *Repo[T] {
	return r.withPage(pageLimit, n, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Limit(n)
	})
}

// Offset skips the first n rows of a read. Get, GetByKeys, FirstOrCreate and
// FirstOrInit ignore it, and a write by key refuses it (see Where).
func (r *Repo[T]) Offset(n int) *Repo[T] {
	return r.withPage(pageOffset, n, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Offset(n)
	})
}

// withPage is withScope for a Limit or Offset scope, recording its bound and n.
func (r *Repo[T]) withPage(bound pageBound, n int, sc Scope[T]) *Repo[T] {
	c := r.withScope(scopePage, sc)
	c.readScopes[len(c.readScopes)-1].bound, c.readScopes[len(c.readScopes)-1].n = bound, n
	return c
}

// paging returns the view's effective Limit and Offset (the last of each wins):
// limit and whether one is set, and the offset (0 when none is set).
func (r *Repo[T]) paging() (limit int, capped bool, offset int) {
	for _, sc := range r.readScopes {
		switch sc.bound {
		case pageLimit:
			limit, capped = sc.n, true
		case pageOffset:
			offset = sc.n
		}
	}
	return limit, capped, offset
}

// Scopes returns a Repo view with reusable scopes added, in order. Each scope is a
// function over the query builder, so teams can package and share common filters. A scope
// applies in full to every read, key lookups included, and its conditions to every write
// by key, which refuses the other clauses (see Where). So keep ordering and paging out of
// a scope meant for those.
func (r *Repo[T]) Scopes(scopes ...Scope[T]) *Repo[T] {
	c := *r
	c.readScopes = slices.Clone(r.readScopes)
	for _, sc := range scopes {
		c.readScopes = append(c.readScopes, readScope[T]{fn: sc, kind: scopeFilter})
	}
	return &c
}

// selectBuilder constructs a query.SelectBuilder[T] carrying the soft-delete scope
// and every composed read scope — the single place orm reads turn into a query.
func (r *Repo[T]) selectBuilder() (*query.SelectBuilder[T], error) {
	return r.viewBuilder(scopePage)
}

// viewBuilder is selectBuilder restricted to the read scopes of kind at most
// upTo: scopeFilter for key lookups, scopeOrder for lookups that keep the view's
// order but not its paging, scopePage for everything.
func (r *Repo[T]) viewBuilder(upTo scopeKind) (*query.SelectBuilder[T], error) {
	s, err := r.schema()
	if err != nil {
		return nil, err
	}
	q := query.Select[T](r.sess)
	if pred, ok := r.scopePredicate(s); ok {
		q = q.Where(pred)
	}
	for _, sc := range r.readScopes {
		if sc.kind <= upTo {
			q = sc.fn(q)
		}
	}
	return q, nil
}

// writeConditions returns the conditions of the view's Where, Filter and Scopes for the
// statement of the write verb, which goes by key when keyed is set. A view with another
// clause, or a statement that would write every row, is an error.
func (r *Repo[T]) writeConditions(verb string, keyed bool) ([]sqlgen.Expr, error) {
	if keyed && len(r.readScopes) == 0 {
		return nil, nil
	}
	q := query.Select[T](r.sess)
	for _, sc := range r.readScopes {
		q = sc.fn(q)
	}
	return capture.WriteWhere(q, verb, keyed)
}

// First returns the first row matching the current scopes, or liteorm.ErrNoRows.
func (r *Repo[T]) First(ctx context.Context) (T, error) {
	var zero T
	q, err := r.rowBuilder(scopePage)
	if err != nil {
		return zero, err
	}
	got, err := q.First(ctx)
	if err != nil {
		return zero, err
	}
	if err := r.loadRelations(ctx, &got); err != nil {
		return zero, err
	}
	if err := fireAfterFind(ctx, (*Event[T])(nil), r.sess, reflect.ValueOf(&got).Elem()); err != nil {
		return zero, err
	}
	return got, nil
}

// Count returns how many rows match the current scopes, ignoring their order, limit
// and offset. A scope that locks the rows is an error (see query.SelectBuilder.Count).
func (r *Repo[T]) Count(ctx context.Context) (int64, error) {
	q, err := r.selectBuilder()
	if err != nil {
		return 0, err
	}
	return q.Count(ctx)
}

// Exists reports whether any row matches the current scopes, ignoring their order,
// limit and offset. With a scope that locks the rows it locks the one it finds.
func (r *Repo[T]) Exists(ctx context.Context) (bool, error) {
	q, err := r.selectBuilder()
	if err != nil {
		return false, err
	}
	return q.Exists(ctx)
}

// FindInBatches processes every row matching the current scopes in chunks of
// batchSize, calling fn once per non-empty batch. It walks the table by keyset on
// the primary key (WHERE pk > cursor ORDER BY pk LIMIT batchSize), so memory stays
// bounded regardless of total rows — the batched-callback scan for backfills and
// exports. It honors the soft-delete scope and any composed Where/Filter/Scopes,
// and imposes its own primary-key order, so the view's OrderBy does not apply.
// The view's Offset and Limit page the scan as a whole, in primary-key order:
// Offset(n) skips the first n matching rows once, and Limit(n) caps the total
// number of rows handed to fn across all batches (Limit(0) hands none). It
// requires a single-column primary key. Iteration stops when the rows (or the
// limit) run out or fn returns an error (which is propagated). A batchSize <= 0
// defaults to 100.
func (r *Repo[T]) FindInBatches(ctx context.Context, batchSize int, fn func(batch []T) error) error {
	s, err := r.schema()
	if err != nil {
		return err
	}
	if err := s.requireSinglePK("FindInBatches"); err != nil {
		return err
	}
	if batchSize <= 0 {
		batchSize = 100
	}
	limit, capped, offset := r.paging()
	pkCol := s.PK.Column
	pkExpr := r.qi(pkCol)
	var cursor any
	for {
		n := batchSize
		if capped {
			// A negative limit reaches the builder, which rejects it.
			if n = min(batchSize, limit); n == 0 {
				return nil
			}
		}
		q, err := r.rowBuilder(scopeFilter)
		if err != nil {
			return err
		}
		if cursor != nil {
			q = q.Where(pkExpr+" > ?", cursor)
		} else if offset != 0 {
			q = q.Offset(offset)
		}
		batch, err := q.OrderBy(query.OrderExpr(pkExpr + " ASC")).Limit(n).All(ctx)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := r.loaded(ctx, batch); err != nil {
			return err
		}
		if err := fn(batch); err != nil {
			return err
		}
		if len(batch) < n {
			return nil
		}
		limit -= len(batch)
		last := batch[len(batch)-1]
		key, err := scan.KeyRow[T](r.sess.Dialect(), []string{pkCol}, scan.Values(&last, []string{pkCol}))
		if err != nil {
			return err
		}
		cursor = key[0]
	}
}
