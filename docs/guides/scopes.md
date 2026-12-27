# Scopes

A scope is a reusable, named filter — the unit a team packages common conditions in (`ActiveOnly`, `OwnedBy(user)`, `Published`) and shares across queries and writes by key. The [orm Repo](crud.md) applies scopes with `Repo.Scopes(...)`, and because each is just a typed function over the [query](query.md) builder, scopes compose by chaining.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## What a scope is

`orm.Scope[T]` is a function that receives a query builder and returns it, having added conditions:

```go
type Scope[T any] func(*query.SelectBuilder[T]) *query.SelectBuilder[T]
```

Because it takes and returns the builder, a scope can add a `Where`, an `OrderBy`, a `Limit`, or anything else the builder exposes — and several scopes chain into one read. With a join in it, the key of a lookup and the soft-delete filter stay those of the model's own table, whatever columns the other one has. A parameterless scope is just such a function; a parameterized one is a constructor that returns a closure. The examples use the [orm guide's](orm.md) `Post` with one more field, `PublishedAt sql.NullTime` (column `published_at`):

```go
// A bare scope: no arguments, references only the row.
func Published(b *query.SelectBuilder[Post]) *query.SelectBuilder[Post] {
	return b.Where("published_at IS NOT NULL")
}

// A parameterized scope: a constructor that closes over its argument.
func OwnedBy(id int64) orm.Scope[Post] {
	return func(b *query.SelectBuilder[Post]) *query.SelectBuilder[Post] {
		return b.Where("author_id = ?", id)
	}
}
```

## Applying and composing scopes

Pass one or more scopes to `Repo.Scopes`; they apply in order, and the result is a Repo view you finish with any read verb. The soft-delete scope still applies underneath, so a scoped read never leaks deleted rows by accident — and eager loads (`orm.Load`, `orm.LoadPath`) apply it to the related model too, unless you pass `orm.LoadIncludeDeleted()`:

```go
posts := orm.NewRepo[Post](db)

mine, _ := posts.
	Scopes(Published, OwnedBy(ada.ID)).
	OrderBy(query.Desc(query.Col[time.Time]("created_at"))).
	Limit(10).
	Find(ctx)
```

`Scopes` returns a *new* Repo view and leaves the original untouched — the scope slice is copied, so sibling views never alias each other's chain. That means you can build a base view once and branch off it:

```go
active := posts.Scopes(Published)

recent, _ := active.OrderBy(query.Desc(query.Col[time.Time]("created_at"))).Limit(10).Find(ctx)
count, _  := active.Scopes(OwnedBy(ada.ID)).Count(ctx)
```

`Scopes` composes freely with the Repo's inline read surface (`Where`, `Filter`, `OrderBy`, `Limit`, `Offset`) and every finisher (`Find`, `First`, `Count`, `Exists`, and the key lookups `Get`, `GetMany`, `FirstOrCreate`, `FirstOrInit`), so a tenant scope confines `Get(ctx, id)` exactly as it confines `Find` — reach for a named scope when the filter is reused, and inline `Where`/`Filter` for a one-off. The key lookups ignore the view's `OrderBy`, `Limit` and `Offset`; `FirstOrCreate` and `FirstOrInit` keep its `OrderBy` and ignore its `Limit` and `Offset`. A scope's filter confines what `FirstOrCreate` finds, not what it writes: when nothing matches it inserts `v` as given, so set the fields a scope filters on (the tenant, say) yourself, or the new row lands outside the view. See [CRUD with the Repo](crud.md) for that surface.

## Writes stay in the view

The conditions of a view — from `Scopes`, `Where` and `Filter` — hold for its writes by key as well. `Update`, `UpdateOnly`, `Save`, `Delete`, `ForceDelete` and `Restore` add them to the key in the statement, so a row outside the view isn't touched and the call returns `liteorm.ErrNoRows`, as for a key that no row has:

```go
mine := posts.Scopes(OwnedBy(ada.ID))

err := mine.Update(ctx, &p) // ErrNoRows when p's row belongs to someone else
err = mine.Delete(ctx, &p)  // the same
```

- **The database's row counts, not the struct.** The condition is checked against the row as it is stored. What `p.AuthorID` says makes no difference, and an update that writes the column can move the row out of the view.
- **Conditions only.** A write by key on a view with an order, a limit, an offset, a join, a lock or another clause is an error that names the clause, and nothing runs. Branch such views off for the reads, as above.
- **`Save`** updates the row when it is in the view, returns `ErrNoRows` when it exists outside, and inserts it when no row has the key.
- **Inserts aren't confined.** `Create`, `CreateMany`, `CreateIfAbsent`, `CreateManyIfAbsent` and `CreateWithRelations` store `v` as given, whatever the view's conditions, and so do `Upsert` and `UpsertMany` with `DoNothing()`.
- **An upsert that updates is refused.** It finds the row by the conflict columns alone, so it could change the row of another owner. `mine.Upsert(ctx, &p, query.OnConflict("slug"))` is an error on every backend, before a hook runs or a statement is sent. Use `Save`, or `Create` and `Update`, on the view, or `posts.Upsert` where every row may be updated. A join, a grouping or another clause that can leave rows out counts as a condition; an order, a limit and an offset are ignored.
- **MySQL** refuses a condition with a subquery on the table that is written (error 1093). A condition with a subquery on another table works on every backend.

A condition also makes a write depend on what the row held when it was read, such as its version: `posts.Where("version = ?", read).Update(ctx, &p)` is `ErrNoRows` when someone else has changed the row since.

## Scopes and soft delete

Soft-delete visibility is its own tri-state scope, orthogonal to the ones you write: `IncludeDeleted()` and `OnlyDeleted()` return Repo views that widen or invert the default "live rows only" filter. They chain with your scopes, so you can combine a business filter with a delete-visibility scope in the same read:

```go
// published posts, including soft-deleted ones
archived, _ := posts.IncludeDeleted().Scopes(Published).Find(ctx)
```

The tri-state scopes are covered in full — with `ForceDelete` and `Restore` — in [soft delete](soft-delete.md).

## Where to next

- [CRUD with the Repo](crud.md) — the inline read surface scopes compose with.
- [Soft delete](soft-delete.md) — the tri-state delete-visibility scopes.
- [The query builder](query.md) — the builder a scope transforms; drop to it for joins, unions, and grouping.
