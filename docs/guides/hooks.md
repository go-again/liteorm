# Hooks

Hooks are typed, context-first lifecycle methods that run around operations through the [orm repository](orm.md). You opt a model into a hook by implementing a method on `*T`; the repository fires it automatically. The repository looks for hooks at run time, so a method whose name or signature doesn't match is not a hook and never runs; [pin each hook](#pin-each-hook-at-compile-time) with a one-line interface assertion so the compiler catches a mismatch.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## The lifecycle methods

| Operation | Before | After |
| --- | --- | --- |
| create | `BeforeSave`, `BeforeCreate` | `AfterCreate`, `AfterSave` |
| update | `BeforeSave`, `BeforeUpdate` | `AfterUpdate`, `AfterSave` |
| delete | `BeforeDelete` | `AfterDelete` |
| read | — | `AfterFind` |

`BeforeSave`/`AfterSave` fire on **both** create and update — `BeforeSave` runs before the operation-specific `BeforeCreate`/`BeforeUpdate`, and `AfterSave` runs after `AfterCreate`/`AfterUpdate` — so a validation or normalization common to every write lives in one place. `AfterFind` runs after a read hydrates a row (covered [below](#afterfind-the-read-hook)).

### Which verbs fire which hooks

| Repository verb | Hooks fired |
| --- | --- |
| `Create` | the create set |
| `CreateInBatches` | the create set, for every row: each batch runs every row's `Before*` hooks, then one multi-row `INSERT`, then every row's `After*` hooks; on a `*liteorm.DB` a call of several batches runs in one transaction, so a hook error rolls back every batch |
| `CreateWithRelations` | the create set, for each row it inserts, around that row's own `INSERT`: the owner's `After*` hooks run before its children are written. None for a many-to-many target it only links |
| `Upsert` | the create set, whether the row was inserted or updated (it is one statement) |
| `CreateIfAbsent` | the `Before*` hooks of the create set, then its `After*` hooks when the row was stored and none when it was there |
| `UpsertInBatches` | the create set, for every row, as `CreateInBatches`; a generated key isn't read back, so an `After*` hook sees the key the element had |
| `CreateInBatchesIfAbsent` | the `Before*` hooks of the create set for every row, as `CreateInBatches`, then its `After*` hooks for the rows that were stored; a model with an `After*` hook is inserted row by row |
| `Save` | the set of the write it runs: the create set when it inserts, the update set when it updates |
| `FirstOrCreate` | `AfterFind` when a row is found; the create set when it inserts |
| `FirstOrInit` | `AfterFind` when a row is found; nothing otherwise |
| `Update`, `Updates` | the update set |
| `Restore` | the update set |
| `Delete`, `ForceDelete` | the delete set, for a soft delete too |
| `DeleteMatching` | none: it loads no row |
| `Get`, `GetByKeys`, `First`, `Find`, `FindInBatches` | `AfterFind`, once per returned row |
| the same reads with `Preload` | `AfterFind` of the related rows first, then of each returned row |
| `orm.Load`, `orm.LoadPath`, `Preloader.Load`, `Preloader.LoadOne` | `AfterFind` of the related rows, [once per row read](#related-rows); none for the parents |
| `Count`, `Exists` | none |

The `orm.Assoc` methods (`Append`, `Delete`, `Clear`, `Replace`, `Count`) and the `query` builder fire no hooks.

Every hook has the same signature, taking a `context.Context` and a typed `*orm.Event[T]`, and returning an `error`:

```go
func (p *Post) BeforeCreate(ctx context.Context, ev *orm.Event[Post]) error {
	if ev.Model.Slug == "" {
		ev.Model.Slug = slugify(ev.Model.Title)
	}
	return nil
}
```

Implement only the hooks you need. The repository looks once per type which hooks `*T` has, so models without hooks pay nothing.

Declare hooks on a pointer receiver, as above. A method on the value receiver (`func (p Post) BeforeCreate(...)`) is in `*T`'s method set too, so it fires and passes the [compile-time pin](#pin-each-hook-at-compile-time), but it runs on a copy of the model: an assignment to `p.Slug` is lost and never written. Only a change made through the pointer — the receiver of a pointer-receiver hook, or `ev.Model` — reaches the write.

### Hooks of an embedded struct

A hook declared on a struct runs for every model that embeds it. Write it once on the base, with the base's own event:

```go
type Base struct {
	ID string `orm:"id,pk"`
}

func (b *Base) BeforeCreate(ctx context.Context, ev *orm.Event[Base]) error {
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	return nil
}

type Post struct {
	Base
	Title string
}
```

Creating a `Post` runs `Base.BeforeCreate`. There `ev.Model` and the receiver are the post's own `Base`, so the key it sets is written; the rest of the post is out of its sight. Which hook runs follows Go's promotion of methods, for each hook on its own:

- One runs, not several. A `BeforeCreate` of `Post` hides that of `Base`, and a less nested struct's hides a deeper one's. To run both, call the hidden one: a hook of `Post` may take an `*orm.Event[Base]` too, and pass it on with `p.Base.BeforeCreate(ctx, ev)`.
- Two structs embedded side by side that both have the hook hide each other, and neither runs. LiteORM logs a [warning](#a-method-that-never-runs); declare the hook on the model and call both from it.
- A named field promotes nothing, also with the `embedded` tag that makes its fields columns of the model.
- An embedded pointer that is nil is allocated for its hook.

## The Event handle

`orm.Event[T]` is the narrow, explicit handle passed to every hook. It carries:

- `ev.Model` — the typed `*T` being operated on, or the part of it that a hook [of an embedded struct](#hooks-of-an-embedded-struct) is declared on. Mutate it in a `Before*` hook to change what gets persisted (the slug example above), or read it in an `After*` / `AfterFind` hook.
- `ev.Sess` — the executing `liteorm.Session`. When the write runs inside a transaction, this is that transaction, so anything you do through it commits or rolls back atomically with the write — see [transactions](transactions.md).
- `ev.Columns` — on the create and update paths (`Create`, `CreateInBatches`, `CreateWithRelations`, `Upsert`, `UpsertInBatches`, `Update`, `Updates`, `Save`, and `Restore`, where it is the soft-delete column followed by any `autoupdatetime` columns), the resolved set of columns the write touches (after any `Select`/`Omit`); nil on read and delete hooks. It is advisory: changing it doesn't change which columns are written. So a field that `BeforeUpdate` sets is stored by `Update` and `Save`, but by `Updates` only when the call names its column. An audit hook can record exactly which columns changed without diffing the row by hand.

```go
func (p *Post) AfterCreate(ctx context.Context, ev *orm.Event[Post]) error {
	// ev.Sess is the same session (or tx) the Create ran on.
	return orm.NewRepo[AuditEntry](ev.Sess).
		Create(ctx, &AuditEntry{Action: "post.created", PostID: ev.Model.ID})
}
```

In an `AfterCreate` hook the model's generated primary key is already populated, because the repository reads it back before firing the hook.

## AfterFind: the read hook

`AfterFind` fires after a read hydrates a row, on every orm repository read path — `Get`, `GetByKeys`, `First`, `Find`, `FindInBatches` (once per element), and the found path of `FirstOrCreate`/`FirstOrInit`. Use it to derive a transient field, decrypt or transform a value, or enrich the model on the way out:

```go
func (u *User) AfterFind(ctx context.Context, ev *orm.Event[User]) error {
	u.DisplayName = strings.TrimSpace(u.First + " " + u.Last)
	return nil
}
```

It does not fire when a read matches nothing (`Get` of a missing key returns `ErrNoRows` and runs no hook). A returned error fails the read, symmetric with how `BeforeCreate` aborts a write.

Don't read the same model type through the repository inside its own `AfterFind`: `orm.NewRepo[User](ev.Sess).Get(...)` inside `User.AfterFind` fires `AfterFind` again and recurses without bound. Use `query.Select[User]` there, which fires no hooks.

### Related rows

`orm.Load`, `orm.LoadPath` and a `Preloader` run the `AfterFind` hook of every related row they read, so a value that a hook derives or decrypts is there whichever way the row was read.

- **A row's own relations come first.** With `LoadPath(ctx, db, authors, "Posts.Comments")` the comments' hooks run, then those of the posts, which see their comments. A related row isn't assigned to its parent yet, so its hook can't see the parent.
- **The parents' hooks don't run again.** They ran when the parents were read, before this load. To let a hook see its row's relations, load them with the read: with [`Repo.Preload`](associations.md#loading-relations-with-the-read) the row's hook runs after its relations are there.
- **Once per row, whatever the number of parents.** When twenty posts have one author, the author's hook runs once, and each post gets a copy of the finished row. A tag linked to several posts counts as one row too. The copies are shallow: what the hook put behind a pointer, a slice or a map is the same for all of them.
- **An error fails the load.** No parent gets the rows of that relation. Relations that were loaded before it stay.
- A model without the hook costs nothing.

**Be careful with a hook that loads relations itself.** Its load runs the hooks of what it reads: when `Author.AfterFind` loads the posts and `Post.AfterFind` loads the author, reading one author never ends. Even without such a circle it runs a query for each row, which is what a batched load is there to avoid. Let the code that reads the rows load their relations, or load inside the hook with `query.Select`, which fires no hooks.

### Which front-end fires it

`AfterFind` is an **orm** hook — it does not fire on a bare `query.Select[T]` read. The `query` builder is the explicit, magic-free front-end by design; reach for the repository when you want lifecycle hooks, and `query` when you want exactly the SQL you wrote and nothing more. (For a transform that must apply on *both* front-ends — like decrypting a column — use a [field codec](field-codecs.md) instead, which lives below both.)

## Errors abort the operation

A hook that returns a non-nil error stops the write. A `Before*` error aborts before any SQL runs; an `After*` error surfaces from the repository call after the row was written — inside a transaction you'd roll back. (A model with a hook-synced [vector index](sqlite-search.md#how-writes-stay-in-sync) is written in a transaction of its own, so there an `After*` error undoes the row too.) Errors are never swallowed, so a failed validation in `BeforeCreate` reliably prevents the insert:

```go
func (u *User) BeforeCreate(ctx context.Context, ev *orm.Event[User]) error {
	if ev.Model.Email == "" {
		return fmt.Errorf("user: email is required")
	}
	return nil
}
```

```go
if err := users.Create(ctx, &User{}); err != nil {
	// err is the hook's error; no row was inserted
}
```

## Pin each hook at compile time

Each hook point is a typed interface — `orm.BeforeCreateHook[T]`, `orm.AfterUpdateHook[T]`, and so on, all parameterized on your model type `T`. A method with a typo in its name or a wrong parameter or result type satisfies none of them, so it compiles and never runs. Pin every hook you implement with a blank assignment; the assertion fails to compile when the method doesn't match:

```go
var (
	_ orm.BeforeCreateHook[Post] = (*Post)(nil)
	_ orm.AfterCreateHook[Post]  = (*Post)(nil)
)
```

The interfaces are `BeforeCreateHook`, `AfterCreateHook`, `BeforeUpdateHook`, `AfterUpdateHook`, `BeforeSaveHook`, `AfterSaveHook`, `BeforeDeleteHook`, `AfterDeleteHook` and `AfterFindHook`. Pin a hook of a base struct on the base: `orm.BeforeCreateHook[Base] = (*Base)(nil)`.

### A method that never runs

When a model has a method with the name of a hook that can't be called, the repository logs it once at `slog.LevelWarn`, to the [logger](observability.md) of the handle, with the model, the method and the reason. The method has another signature (gorm's `BeforeCreate(*gorm.DB) error`, for one), takes the event of a type the model neither is nor embeds, or is one of two that hide each other. It isn't an error, so a model can be shared with code that calls such a method itself. A name with a typo can't be recognized; the pin finds that.

## Where to next

- [The orm front-end](orm.md) — the repository whose writes fire these hooks.
- [Transactions](transactions.md) — `ev.Sess` is the tx your hook runs in.
- [Soft delete](soft-delete.md) — `BeforeDelete` / `AfterDelete` fire on soft deletes too.
