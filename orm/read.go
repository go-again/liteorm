package orm

import (
	"context"
	"fmt"
	"slices"

	"liteorm.org/internal/scan"
	"liteorm.org/query"
)

// Scope is a reusable, named read transformer over the query builder — the unit
// teams package common filters in (ActiveOnly, OwnedBy(user), …) and pass to
// Repo.Scopes, mirroring gorm's Scopes. It receives and returns the builder, so
// scopes compose by chaining.
type Scope[T any] func(*query.SelectBuilder[T]) *query.SelectBuilder[T]

// scopeKind classifies a read scope, so key lookups can apply a view's filters
// without its order or paging.
type scopeKind uint8

const (
	scopeFilter scopeKind = iota // Where, Filter, Scopes
	scopeOrder                   // OrderBy
	scopePage                    // Limit, Offset
)

// readScope is one composed read scope and its kind.
type readScope[T any] struct {
	fn   Scope[T]
	kind scopeKind
}

// withScope returns a Repo view with sc appended to its read scopes. The slice is
// copied so sibling Repo views never alias each other's scope chain.
func (r *Repo[T]) withScope(kind scopeKind, sc Scope[T]) *Repo[T] {
	c := *r
	c.readScopes = append(slices.Clone(r.readScopes), readScope[T]{fn: sc, kind: kind})
	return &c
}

// Where adds a raw predicate fragment (with "?" placeholders) to the read scope.
// It returns a Repo view, so reads stay the orm convenience layer while delegating
// to the query builder underneath.
func (r *Repo[T]) Where(frag string, args ...any) *Repo[T] {
	return r.withScope(scopeFilter, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Where(frag, args...)
	})
}

// Filter adds typed predicates (query.Col[V]…) to the read scope.
func (r *Repo[T]) Filter(preds ...query.Predicate) *Repo[T] {
	return r.withScope(scopeFilter, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Filter(preds...)
	})
}

// OrderBy adds ORDER BY terms to the read scope. Get and GetByKeys ignore it.
func (r *Repo[T]) OrderBy(terms ...string) *Repo[T] {
	return r.withScope(scopeOrder, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.OrderBy(terms...)
	})
}

// Limit caps the number of rows a read returns. Get, GetByKeys, FirstOrCreate and
// FirstOrInit ignore it.
func (r *Repo[T]) Limit(n int) *Repo[T] {
	return r.withScope(scopePage, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Limit(n)
	})
}

// Offset skips the first n rows of a read. Get, GetByKeys, FirstOrCreate and
// FirstOrInit ignore it.
func (r *Repo[T]) Offset(n int) *Repo[T] {
	return r.withScope(scopePage, func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		return b.Offset(n)
	})
}

// Scopes appends reusable scopes to the read, in order. Each scope is a function
// over the query builder, so teams can package and share common filters. A scope
// applies in full to every read, key lookups included, so keep ordering and
// paging out of a scope meant for those.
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
	s, err := SchemaOf[T]()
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

// First returns the first row matching the current scopes, or liteorm.ErrNoRows.
func (r *Repo[T]) First(ctx context.Context) (T, error) {
	var zero T
	q, err := r.selectBuilder()
	if err != nil {
		return zero, err
	}
	got, err := q.First(ctx)
	if err != nil {
		return zero, err
	}
	if err := fireAfterFindPtr(ctx, r.sess, &got); err != nil {
		return zero, err
	}
	return got, nil
}

// Count returns how many rows match the current scopes.
func (r *Repo[T]) Count(ctx context.Context) (int64, error) {
	q, err := r.selectBuilder()
	if err != nil {
		return 0, err
	}
	return q.Count(ctx)
}

// Exists reports whether any row matches the current scopes.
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
// bounded regardless of total rows — the batched-callback scan gorm and xorm ship,
// for backfills and exports. It honors the soft-delete scope and any composed
// Where/Filter/Scopes, but imposes its own primary-key ordering, so do not combine
// it with OrderBy; it requires a single-column primary key. Iteration stops when a
// short batch is returned or fn returns an error (which is propagated). A
// batchSize <= 0 defaults to 100.
func (r *Repo[T]) FindInBatches(ctx context.Context, batchSize int, fn func(batch []T) error) error {
	s, err := SchemaOf[T]()
	if err != nil {
		return err
	}
	if len(s.PKs) != 1 {
		return fmt.Errorf("orm: FindInBatches requires a single-column primary key on %T", *new(T))
	}
	if batchSize <= 0 {
		batchSize = 100
	}
	pkCol := s.PK.Column
	pkExpr := r.qi(pkCol)
	var cursor any
	for {
		q, err := r.selectBuilder()
		if err != nil {
			return err
		}
		if cursor != nil {
			q = q.Where(pkExpr+" > ?", cursor)
		}
		batch, err := q.OrderBy(pkExpr + " ASC").Limit(batchSize).All(ctx)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := fireAfterFind(ctx, r.sess, batch); err != nil {
			return err
		}
		if err := fn(batch); err != nil {
			return err
		}
		if len(batch) < batchSize {
			return nil
		}
		last := batch[len(batch)-1]
		cursor = scan.Values(&last, []string{pkCol})[0]
	}
}
