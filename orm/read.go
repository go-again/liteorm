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
type readScope struct {
	fn    func(*builder) *builder
	kind  scopeKind
	bound pageBound
	n     int
}

// with makes v the view of r with sc appended to its read scopes. The slice is copied so
// sibling Repo views never alias each other's scope chain.
func (r *repoCore) with(v *repoCore, sc readScope) {
	r.view(v, func(c *repoCore) { c.readScopes = append(slices.Clone(r.readScopes), sc) })
}

// Where returns a Repo view with a raw predicate fragment (with "?" placeholders) added
// to its conditions. A query.Column among args is written into it as its name, as in
// [query.SelectBuilder.Where].
//
// The conditions of a view, which Filter and Scopes add to too, confine its reads and its
// writes by key: Update, UpdateOnly, Save, Delete, ForceDelete and Restore change a row only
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
// Create, CreateMany, CreateIfAbsent and CreateWithRelations don't look at the
// conditions. Upsert and UpsertMany, which could update a row outside them, are an
// error on a view that has any, except with DoNothing.
func (r *Repo[T]) Where(frag string, args ...any) *Repo[T] {
	v := new(Repo[T])
	r.core.where(&v.core, frag, args)
	return v
}

// Filter returns a Repo view with typed predicates (query.Col[V]…) added to its
// conditions, which hold for reads and for writes by key (see Where).
func (r *Repo[T]) Filter(preds ...query.Predicate) *Repo[T] {
	v := new(Repo[T])
	r.core.filter(&v.core, preds)
	return v
}

// OrderBy returns a Repo view with ORDER BY terms for its reads, in call order: a typed
// column with query.Asc or query.Desc (validated against the model and quoted by the
// dialect) or a raw fragment with query.RawOrderTerm (emitted verbatim). A typed
// term puts NULLs first ascending and last descending on every backend (see
// query.OrderTerm). Get and GetMany ignore the order, and a write by key refuses it
// (see Where).
func (r *Repo[T]) OrderBy(terms ...query.OrderTerm) *Repo[T] {
	v := new(Repo[T])
	r.core.orderBy(&v.core, terms)
	return v
}

// Limit caps the number of rows a read returns. Get, GetMany, FirstOrCreate and
// FirstOrInit ignore it, and a write by key refuses it (see Where).
func (r *Repo[T]) Limit(n int) *Repo[T] {
	v := new(Repo[T])
	r.core.page(&v.core, pageLimit, n)
	return v
}

// Offset skips the first n rows of a read. Get, GetMany, FirstOrCreate and
// FirstOrInit ignore it, and a write by key refuses it (see Where).
func (r *Repo[T]) Offset(n int) *Repo[T] {
	v := new(Repo[T])
	r.core.page(&v.core, pageOffset, n)
	return v
}

// scoped appends the scope that applies n scopes of the caller's.
func (r *repoCore) scoped(v *repoCore, n int, fn func(*builder) *builder) {
	if n == 0 {
		*v = *r
		return
	}
	r.with(v, readScope{kind: scopeFilter, fn: fn})
}

func (r *repoCore) where(v *repoCore, frag string, args []any) {
	r.with(v, readScope{kind: scopeFilter, fn: func(b *builder) *builder { return b.Where(frag, args...) }})
}

func (r *repoCore) filter(v *repoCore, preds []query.Predicate) {
	r.with(v, readScope{kind: scopeFilter, fn: func(b *builder) *builder { return b.Filter(preds...) }})
}

func (r *repoCore) orderBy(v *repoCore, terms []query.OrderTerm) {
	r.with(v, readScope{kind: scopeOrder, fn: func(b *builder) *builder { return b.OrderBy(terms...) }})
}

// page appends the Limit or Offset scope of n.
func (r *repoCore) page(v *repoCore, bound pageBound, n int) {
	r.with(v, readScope{kind: scopePage, bound: bound, n: n, fn: func(b *builder) *builder {
		if bound == pageLimit {
			return b.Limit(n)
		}
		return b.Offset(n)
	}})
}

// paging returns the view's effective Limit and Offset (the last of each wins):
// limit and whether one is set, and the offset (0 when none is set).
func (r *repoCore) paging() (limit int, capped bool, offset int) {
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
	scopes = append([]Scope[T](nil), scopes...)
	v := new(Repo[T])
	r.core.scoped(&v.core, len(scopes), func(b *builder) *builder {
		q := (*query.SelectBuilder[T])(b)
		for _, sc := range scopes {
			q = sc(q)
		}
		return (*builder)(q)
	})
	return v
}

// selectBuilder starts a SELECT carrying the soft-delete scope
// and every composed read scope — the single place orm reads turn into a query.
func (r *repoCore) selectBuilder() (*builder, error) {
	return r.viewBuilder(scopePage)
}

// viewBuilder is selectBuilder restricted to the read scopes of kind at most
// upTo: scopeFilter for key lookups, scopeOrder for lookups that keep the view's
// order but not its paging, scopePage for everything.
func (r *repoCore) viewBuilder(upTo scopeKind) (*builder, error) {
	s, err := r.schema()
	if err != nil {
		return nil, err
	}
	q := newSelect(r.sess, r.model)
	if s.SoftDelete != nil && r.scope != scopeAll {
		// Next to a join of the caller's the column is written with its table.
		cond := "? IS NULL"
		if r.scope == scopeDeleted {
			cond = "? IS NOT NULL"
		}
		q = q.Where(cond, query.Col[any](s.SoftDelete.Column))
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
func (r *repoCore) writeConditions(verb string, keyed bool) ([]sqlgen.Expr, error) {
	if keyed && len(r.readScopes) == 0 {
		return nil, nil
	}
	q := newSelect(r.sess, r.model)
	for _, sc := range r.readScopes {
		q = sc.fn(q)
	}
	return capture.WriteWhere(q, r.model, verb, keyed)
}

// First returns the first row matching the current scopes, or liteorm.ErrNoRows.
func (r *Repo[T]) First(ctx context.Context) (T, error) {
	var v T
	err := r.core.first(ctx, &v)
	return v, err
}

// first is First into the struct that dst points to.
func (r *repoCore) first(ctx context.Context, dst any) error {
	q, err := r.rowBuilder(scopePage)
	if err != nil {
		return err
	}
	if err := first(ctx, q, dst); err != nil {
		return err
	}
	return r.hydrated(ctx, dst)
}

// Count returns how many rows match the current scopes, ignoring their order, limit
// and offset. A scope that locks the rows is an error (see query.SelectBuilder.Count).
func (r *Repo[T]) Count(ctx context.Context) (int64, error) {
	return r.core.count(ctx)
}

func (r *repoCore) count(ctx context.Context) (int64, error) {
	q, err := r.selectBuilder()
	if err != nil {
		return 0, err
	}
	return q.Count(ctx)
}

// Exists reports whether any row matches the current scopes, ignoring their order,
// limit and offset. With a scope that locks the rows it locks the one it finds.
func (r *Repo[T]) Exists(ctx context.Context) (bool, error) {
	return r.core.exists(ctx)
}

func (r *repoCore) exists(ctx context.Context) (bool, error) {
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
// requires a single-column primary key. fn may change the rows and the slice it gets,
// by sorting it for one: each batch is a slice of its own, and the next one starts after
// the last key that was read. Iteration stops when the rows (or the limit) run out or
// fn returns an error (which is propagated). A batchSize <= 0 defaults to 100.
func (r *Repo[T]) FindInBatches(ctx context.Context, batchSize int, fn func(batch []T) error) error {
	return r.core.findInBatches(ctx, batchSize, func(batch any) error { return fn(*batch.(*[]T)) })
}

// findInBatches is FindInBatches with fn called on a pointer to each batch.
func (r *repoCore) findInBatches(ctx context.Context, batchSize int, fn func(batch any) error) error {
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
	pk := query.Col[any](pkCol)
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
			q = q.Where("? > ?", pk, cursor)
		} else if offset != 0 {
			q = q.Offset(offset)
		}
		out := reflect.New(reflect.SliceOf(r.model))
		if err := all(ctx, q.OrderBy(query.Asc(pk)).Limit(n), out.Interface()); err != nil {
			return err
		}
		batch := out.Elem()
		if batch.Len() == 0 {
			return nil
		}
		got := batch.Len()
		// The hooks and fn may change the rows and the slice, so the key to go on from is
		// taken before they run.
		if got == n {
			if cursor, err = scan.KeptKeyOf(r.sess.Dialect(), batch.Index(got-1), pkCol); err != nil {
				return err
			}
		}
		if err := r.loaded(ctx, out.Interface()); err != nil {
			return err
		}
		if err := fn(out.Interface()); err != nil {
			return err
		}
		if got < n {
			return nil
		}
		limit -= got
	}
}
