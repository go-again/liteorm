# Associations

LiteORM's [orm front-end](orm.md) models four kinds of association — has-many, has-one, belongs-to, and many-to-many (plus polymorphic ownership as a variant of has-many / has-one) — as struct fields, and loads them with one explicit, batched call. There is no lazy loading: you eager-load a relation when you want it, or you simply don't have the data. That trade buys you predictable, N+1-safe queries — loading a relation is one query, never one-per-parent (or one per chunk of keys, when there are more parents than one statement can bind).

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Declaring relations

You declare a relation by giving a model a field whose type is another model, a slice of one, or a pointer to either. The kind is inferred from the shape, and the foreign key is inferred by convention — with a hard error if it can't be found, so a typo never becomes silent wrong SQL.

```go
type Author struct {
	ID    int64
	Name  string
	Email string `orm:"email,unique"`
	Posts []Post // has-many: the FK author_id lives on Post
}

func (Author) TableName() string { return "authors" }

type Post struct {
	ID          int64
	AuthorID    int64 `orm:"author_id"`
	Title       string
	Slug        string       `orm:"slug,unique"`
	PublishedAt sql.NullTime `orm:"published_at"`
	Author      *Author      // belongs-to: the FK author_id lives on Post
	Tags        []Tag        `orm:"m2m:post_tags"` // many-to-many via post_tags
	Comments    []Comment    // has-many: the FK post_id lives on Comment
}

func (Post) TableName() string { return "posts" }
```

### Has-many

A slice field whose element is another model: `Author.Posts []Post`. The foreign key lives on the *target* (`post.author_id`) and references the owner's primary key. By convention the key is `<owner_type>_id` — here `author_id`. If that column doesn't exist on the target, resolving the owner model fails with an error telling you to add it or set `orm:"fk:<col>"`; every orm call on the model (`AutoMigrate`, the `Repo` verbs, `Load`) returns that error.

### Belongs-to

A single-model field (often a pointer): `Post.Author *Author`. The foreign key lives on the *owner* (`post.author_id`) and references the target's primary key. The key is the one named after the *field*, so a model can refer to one type twice:

```go
type Ticket struct {
	ID         int64
	UserID     int64
	ApproverID int64
	User       *User // user_id
	Approver   *User // approver_id
}
```

When the model has no key of that name, the one named after the target's type is used: a `Writer *Author` joins on `author_id`. That works for one relation only. If another belongs-to of the model joins on that column too, resolving the model fails with an error that names both fields, since one of them must mean another key. Say which with `fk`.

### Has-one

Also a single-model field (`User.Profile *Profile`), but the foreign key lives on the *target* (`profile.user_id`) and references the owner's primary key — the mirror image of belongs-to. By convention the key is `<owner_type>_id`.

Has-one and belongs-to have the same Go shape (a non-slice struct or pointer), so LiteORM tells them apart by **where the foreign key is**: it looks for the key on the owner first (belongs-to), and falls through to the target (has-one) when the owner doesn't carry it. If neither side has the key, you get a hard error that names the columns it looked for on each. Override the column with `fk` (and the referenced key with `references`); the override is read against whichever side owns the key.

### Many-to-many

A slice field tagged with the junction table: `Post.Tags []Tag \`orm:"m2m:post_tags"\``. The junction links the two primary keys; by convention its columns are `<owner_type>_id` and `<target_type>_id` (`post_id`, `tag_id`); `joinfk` and `joinref` name others. In a relation of a type with itself both would have one name, so there the target's column is named after the field: `User.Friends []User` joins on `user_id` and `friend_id`. Two columns of one name are an error, also when the tag gives them. `fk` and `references` name the columns the junction refers to, of the owner and of the target, when they are not the primary keys. `AutoMigrate` creates the junction table for you when it doesn't exist, giving each key column the column type of the key it references, including an explicit `type:` (a `string` key tagged `type:uuid` gets a `uuid` column); a column referencing an auto-increment key gets the plain integer type. When the junction table has a model of its own, for columns of its own or a key, pass that model to the same `AutoMigrateAll`, in any place, or migrate it first: the table is then made from the model.

### Polymorphic (has-many / has-one)

When one table is owned by *several* owner types — `Toy` rows that belong to a `User` or a `Pet` — tag the relation `polymorphic`. The target carries two columns instead of one: an owner id and an owner *type*, so a single query can tell which kind of owner a row belongs to.

```go
type Toy struct {
	ID        int64
	Name      string
	OwnerID   sql.NullInt64 `orm:"owner_id"`   // nullable: detaching nulls it
	OwnerType string        `orm:"owner_type"` // "users" or "pets"
}

type User struct {
	ID   int64
	Toys []Toy `orm:"polymorphic:Owner"` // toys.owner_id + toys.owner_type
}

type Pet struct {
	ID   int64
	Toys []Toy `orm:"polymorphic:Owner"`
}
```

`polymorphic:Owner` derives the two columns from the `Owner` prefix — `owner_id` and `owner_type` — and the type value written for each owner defaults to that owner's table name (`users`, `pets`). Override the columns with `polymorphicid` / `polymorphictype`, which are enough without `polymorphic` when both are given, and the constant with `polymorphicvalue`. Loading, `Count`, and the `AssociationOf` writes are all scoped to the owner type automatically, so a user's `Load` never sees a pet's toys. A slice field is polymorphic has-many; a single struct/pointer field is polymorphic has-one.

This is the forward direction (owner → its polymorphic children), which covers the common case. The inverse — a `Toy.Owner` field resolving back to *either* a `User` or a `Pet` at runtime — is out of scope: LiteORM's generics-first, no-runtime-dispatch design doesn't model it cleanly. Load the owner explicitly by its concrete type.

### Overriding the inferred keys

When your columns don't follow the convention, override per relation with tags:

- `orm:"fk:<col>"` — the foreign-key column.
- `orm:"references:<col>"` — the referenced (usually primary-key) column.

The values may be column names or Go field names, one for each option, and a name that no column has is an error. In a `gorm:` tag the keys are `foreignKey`, `references` and `many2many`.

A relation declared on an embedded struct (a shared base struct, exported or not) belongs to each model that embeds it, so its keys are inferred from that model: a `Comments []Comment` on a base struct embedded in `Post` joins on `comments.post_id`. A belongs-to looks for its key beside it in the embedded struct first, so a struct embedded with a prefix uses its own key.

A relation is found by the name of its field alone, so one inside an embedded struct has no path of its own. Of two with one name, the model has the one that Go gives the name to, else the less nested one. Two that are equally near, such as the `Country` in each of two addresses embedded with a prefix, are a schema error. Tag the field in the embedded struct `orm:"-"` and declare the relations on the model:

```go
type Order struct {
	ID              int64
	Shipping        Address  `orm:"embedded,embeddedprefix:ship_"` // CountryID → ship_country_id
	Billing         Address  `orm:"embedded,embeddedprefix:bill_"` // CountryID → bill_country_id
	ShippingCountry *Country `orm:"fk:ship_country_id"`
	BillingCountry  *Country `orm:"fk:bill_country_id"`
}
```

### Constraints and cascading deletes

A relation is a pair of plain columns, and nothing in the database ties the rows together. A `constraint:fk`, `ondelete:` or `onupdate:` option on the field, whichever side it is on, adds a `FOREIGN KEY` to a new table, so that deleting an author can delete or detach the posts; see [foreign keys are opt-in](indexes-constraints.md#foreign-keys-are-opt-in).

### Relations read as gorm reads them

A relation field with a `gorm:` tag, and every relation under `orm.GormNaming`, joins on the columns gorm would join on. That differs from the rules above:

- **A has-one comes before a belongs-to**, except in a relation of a type with itself or with a `belongsTo:` in the tag. When `Boss` has a `DeskID` and `Desk` a `BossID`, gorm takes `Boss.Desk` for a has-one through `desks.boss_id`.
- **The key may be named after the column it refers to**: `Country Country` whose primary key is `Code` joins on `CountryCode`, or on `CountryID` when there is no such field. With `references:Code` alone the key is found the same way.
- **The junction columns too**: `Visited []Country` gives `country_code`. In a relation of a type with itself the target's column is named after the field, `Friends []*User` giving `friend_id`. `joinForeignKey` and `joinReferences` hold Go field names, so `UserID` is the column `user_id`, and a junction name with capitals becomes a table name, `UserLanguage` the table `user_languages`.

Where gorm refuses a model because it finds no key, the rules above still apply, so `Writer *Author` with an `AuthorID` works there too.

## Loading a relation

`orm.Load[Parent, Child](ctx, sess, parents, fieldName)` eager-loads one relation for a slice of parents in a single batched query, then assigns the results back onto each parent's field. It's N+1-safe by construction: one `Load` call is one query regardless of how many parents you pass. The parents' keys go into one `IN` list; past the bind-argument cap (900 values per statement, under every backend's limit) they are split into chunks of keys, one query per chunk, with the results merged. Every parent's field is replaced, so loading again after rows changed drops what no longer matches: a parent whose children were deleted gets an empty slice, and one whose belongs-to row is gone, or whose foreign key is now NULL, gets a nil pointer (the zero value, for a non-pointer field). The query selects the child model's columns the way its repository reads do: a `writeonly` field is not read and stays at its zero value, and a column of the table the model doesn't map is not fetched.

```go
posts := orm.NewRepo[Post](db)
all, _ := posts.Find(ctx)

orm.Load[Post, Author](ctx, db, all, "Author")    // belongs-to: one IN query on author ids
orm.Load[Post, Tag](ctx, db, all, "Tags")         // many-to-many: one JOIN query
orm.Load[Post, Comment](ctx, db, all, "Comments") // has-many: one IN query on post ids

for _, p := range all {
	fmt.Printf("%q by %s — %d tags, %d comments\n",
		p.Title, p.Author.Name, len(p.Tags), len(p.Comments))
}
```

`fieldName` is the Go field name on the parent (`"Author"`, `"Tags"`, `"Comments"`), and the two type parameters are the parent and the child model — the child must match the relation's target type, or `Load` returns an error.

It works in either direction — to load an author's posts, make the author the parent:

```go
authors := []Author{ada}
orm.Load[Author, Post](ctx, db, authors, "Posts")
fmt.Printf("Ada has %d posts\n", len(authors[0].Posts))
```

A parent without related rows gets an empty, non-nil slice, so nil in a slice field means the relation was not loaded. In JSON the two are `[]` and `null`. A to-one field without a row stays nil, or the zero value of a struct, loaded or not. A field that sits in a nil embedded pointer gets its slice as well: the load allocates the embedded struct, as a read does for its columns.

To narrow or order the loaded children, pass `orm.LoadWhere` / `orm.LoadOrderBy` — the filter and order apply to the single batched query, so it stays N+1-safe:

```go
// each author's published posts, newest first — still one query
orm.Load[Author, Post](ctx, db, authors, "Posts",
	orm.LoadWhere("published_at IS NOT NULL"),
	orm.LoadOrderBy(query.Desc(PublishedAt)))
```

They work for every kind of relation and name the columns of the related table. `LoadOrderBy` takes the terms of the builder's [`OrderBy`](query-reading.md#ordering-and-pagination): a typed column (here `PublishedAt := query.Col[time.Time]("published_at")`) is checked against the related model and is always the one of its table, `NULL`s come first ascending and last descending on every backend, and `query.RawOrderTerm` takes SQL as written. A many-to-many load joins the join table, so in raw SQL qualify a column that both tables have, as in `orm.LoadWhere("tags.id > ?", 10)`. The options constrain the one fetch — they do not impose a per-parent limit (a true "top N per parent" needs a window or lateral query, which eager loading doesn't generate; write it with the [query builder](query-advanced.md)).

### Loading relations with the read

`Repo.Preload` puts the load into the read, so one call returns rows with their relations. It takes a relation's Go name or a dotted [path](#nested-loading), and the options above:

```go
post, err := orm.NewRepo[Post](db).
	Preload("Author").
	Preload("Tags").
	Preload("Comments", orm.LoadOrderBy(query.Asc(CreatedAt))).
	Preload("Comments.Author").
	Get(ctx, id)
```

- **Which calls.** `Find`, `First`, `Get`, `GetMany`, `FindInBatches` (for each batch), and a row that `FirstOrCreate` or `FirstOrInit` finds. `Count`, `Exists` and writes ignore it.
- **Queries.** One for the rows and one for each relation, however many rows there are, as with `Load`. The conditions, the order, the limit and a row lock of the view apply to its own rows only.
- **The way back.** Each row gets related rows of its own, never ones it shares with another. A path that goes back where it came from, such as `Preload("Author.Posts")` on posts, therefore copies all posts of an author for each of them, and memory grows with the square of their number. Leave out the way back, or load those posts once and look them up by key.
- **Soft delete.** Deleted related rows are left out, on a view with `IncludeDeleted()` too, unless the path has `orm.LoadIncludeDeleted()`.
- **Errors.** A name that is no relation is an error before anything is read. When loading a relation fails, the read returns the error and no rows. A [scope](scopes.md) that projects columns has to keep the ones the relations join on, the primary key for most and the foreign key for a belongs-to; without them the read is an error.
- **Hooks.** The row's own `AfterFind` hook runs last, and sees its relations.

`Preload` returns a view like the other methods, so a base repository isn't changed by it.

For rows you have already, such as those of a joined `query.Select`, `Load`, `LoadPath` and a [`Preloader`](#nested-loading) do the same. `LoadOne` takes a single row:

```go
post, err := query.Select[Post](tx).Filter(query.Col[int64]("id").Eq(id)).ForUpdate().First(ctx)
if err != nil {
	return err
}
err = orm.NewPreloader[Post](tx).With("Author").With("Tags").LoadOne(ctx, &post)
```

### Hooks of related rows

A related model's [`AfterFind` hook](hooks.md#related-rows) runs for every row a load reads, once per row, after the relations a nested load puts on that row and before the row is assigned to its parents. An error from it fails the load. The hooks of rows you pass to a load ran when you read them, and don't run again; with `Preload` they run after their relations are loaded.

### Soft-deleted related rows

When the related model has a [soft-delete](soft-delete.md) column, every load skips its soft-deleted rows — for all four relation kinds — just as the model's own repository reads do. Pass `orm.LoadIncludeDeleted()` to include them:

```go
orm.Load[Author, Post](ctx, db, authors, "Posts")                            // live posts only
orm.Load[Author, Post](ctx, db, authors, "Posts", orm.LoadIncludeDeleted()) // deleted posts too
```

`AssociationOf(...).Count` follows the same rule, so it agrees with what `Load` returns. The parent repository's scope doesn't carry over: loading children for parents read through `repo.IncludeDeleted()` still skips soft-deleted children unless you pass `orm.LoadIncludeDeleted()`.

### Key types

Owner and related keys are matched by value, not by Go type: an `int64` primary key matches a `uint`, `int32`, `*uint`, `sql.NullInt16`, or `sql.Null[int64]` foreign key, and any `driver.Valuer` key is compared by the value it writes. A `time.Time` key is compared by instant, whatever its location, at the precision the column stores. A nil pointer or NULL foreign key simply has no related row. A number and text are never equal, so an `owner_id` that holds the key of an `int64` as a string doesn't work: a write is an error, and so is a load for which the database finds a row. Text keys are equal when their bytes are. MySQL, MariaDB and SQL Server compare text by a collation, which usually holds `"GO"` and `"go"` equal and lets a foreign key refer to a key in another case; loading leaves such a row out, although `Count` counts it. Store the reference as the key is written, or give both columns a binary collation.

## Nested loading

`orm.LoadPath[Root](ctx, sess, roots, "Author.Company")` walks a dotted relation path, running one batched query per segment (split into chunks of keys past the bind-argument cap, as `Load` is) — so a two-level path is two queries total, never N+1. Each segment is a Go relation field name on the type the previous segment produced.

```go
posts := orm.NewRepo[Post](db)
all, _ := posts.Find(ctx)

// Each post's author, then each of those authors' company — two queries.
orm.LoadPath[Post](ctx, db, all, "Author.Company")
```

To plan several paths at once, use the fluent `Preloader` — each path still costs one query per segment:

```go
orm.NewPreloader[Post](db).
	With("Author").
	With("Tags").
	With("Comments.Author").
	Load(ctx, all)
```

`LoadOne(ctx, &post)` in place of `Load` takes one row instead of a slice.

A self-referential relation may repeat in a path for a bounded-depth tree load — the depth is exactly the number of segments, so there's no unbounded recursion:

```go
// load a category, its children, and its grandchildren — three queries
orm.LoadPath[Category](ctx, db, roots, "Children.Children")
```

Relations that several paths go through are loaded once, whatever the order of the calls: `With("Posts").With("Posts.Comments")` is two queries.

### Ordering each level

`LoadPath` and `Preloader.With` take the options of `Load`. `LoadOrderBy` and `LoadWhere` apply to the last segment of the path only, the rows it names. To order more than one level, give each level a `With` of its own:

```go
// each author's posts by date, each post's comments by age: two queries
orm.NewPreloader[Author](db).
	With("Posts", orm.LoadOrderBy(query.Asc(PublishedAt))).
	With("Posts.Comments", orm.LoadOrderBy(query.Asc(CreatedAt))).
	Load(ctx, authors)
```

`orm.LoadIncludeDeleted()` applies to every segment of its path. A level that several paths share includes its deleted rows when one of them asks for it.

## Writing associations

A write saves one row, never the graph behind it. So that related values are not lost silently, an insert refuses a model whose relation fields hold something it would leave out: a has-many, has-one (polymorphic ones too) or many-to-many field that is not empty, or a belongs-to struct that is set while its foreign key is zero. The error comes before any SQL and names the field.

### Creating a row with its related rows

`CreateWithRelations` inserts a new row together with the rows its has-many, has-one and many-to-many fields hold, then those of their fields, down to the leaves:

```go
post := Post{
	AuthorID: ada.ID,
	Title:    "Hello",
	Slug:     "hello",
	Tags:     []Tag{{ID: goTag.ID}, {Name: "new"}},     // links the first, creates and links the second
	Comments: []Comment{{Body: "First"}, {Body: "Me too"}}, // creates both, with PostID set
}
err := orm.NewRepo[Post](db).CreateWithRelations(ctx, &post)
```

It runs in one transaction, fills in the foreign keys (and the type column of a polymorphic relation), and leaves the new keys in the structs on every backend. It only ever inserts: no existing row is changed, skipped or taken from another owner.

| Field | Zero key | Set key |
| --- | --- | --- |
| has-many, has-one | inserted with a generated key | inserted as [`Create` writes a set key](conventions.md#setting-the-key-of-a-new-row); one that is taken is `liteorm.ErrUnique` |
| many-to-many | inserted, then linked | linked only: the row must exist, soft-deleted or not, or the error matches `liteorm.ErrNoRows`. The struct's other fields are neither written nor looked at |
| belongs-to | not followed | not followed. A struct that is set while its foreign key is zero is an error, unless that key is the one the owner fills in |

- **Order.** The rows go level by level: the owner, all its children, then theirs, each level in the order of the fields. A row that refers to a sibling of its parent, by a key you set, therefore finds it written. Junction rows come last.
- **Hooks.** The create [hooks](hooks.md) and the automatic times run for each inserted row, just before and after its own statement: a `Before*` hook sees the foreign key of its owner, and an `After*` hook runs before the row's children exist. Linked rows fire none.
- **Errors** name the row, as in `Post.Comments[1]`, and wrap the database's error. A nil element, a has-many or has-one child with two owners, and a foreign key that can't hold the owner's key are errors before any SQL.
- **Shared pointers.** A many-to-many target reached twice through one pointer is inserted once and linked each time, so graphs that point back at their owner work. Two structs with equal content are two rows.
- **`Omit`** leaves out columns and relations of the model itself; those of the related rows can't be named. `Only` is an error.
- **Search indexes.** A related row's hook-synced [search index](sqlite-search.md#how-writes-stay-in-sync) is written with it, in the same transaction.

Every row takes a statement of its own. For a long list, name the field in `Omit` and insert it with `CreateMany`; `CreateWithRelations` has no version for a slice of owners either, so loop in a transaction.

When the call fails on a `*liteorm.DB`, also when a hook panics, no row is written and the structs get their old keys back. In your own transaction your rollback decides, and the structs keep the keys they were given, as with `Create`. **So don't reuse them in a retry**: a tag that was inserted before the rollback now has a key, stands for an existing row and fails with `liteorm.ErrNoRows`. Under `TransactionRetry`, build the values inside the callback.

### Writing the rows yourself

To update or move related rows, or to insert them in batches, write each side on its own in one [transaction](transactions.md), and tell the insert to leave the field alone with `Omit`:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if err := orm.NewRepo[Post](tx).Omit("Comments").Create(ctx, &post); err != nil {
		return err
	}
	comments := make([]*Comment, len(post.Comments))
	for i := range post.Comments {
		post.Comments[i].PostID = post.ID
		comments[i] = &post.Comments[i]
	}
	return orm.NewRepo[Comment](tx).CreateMany(ctx, comments, 500)
})
```

The refusal holds for `Create`, `Upsert`, `CreateMany`, `UpsertMany`, and `Save` and `FirstOrCreate` when they insert. It is checked again after the `Before*` [hooks](hooks.md), which may set a field; those that ran SQL have run it by then. A belongs-to struct whose foreign key is set is fine: only the key is written, also when the struct has another one. A write narrowed with `Only` says which columns it writes, so it isn't checked. `Update` and `UpdateOnly` never raise the error: a model loaded with its relations is saved as it is.

### Linking existing rows

`orm.AssociationOf[Owner, Target](sess, &owner, fieldName)` opens a typed write handle over any relation whose foreign key is *not* on the owner — has-many, has-one, or many-to-many — with the operations you'd reach for: `Attach`, `Detach`, `Replace`, `Clear`, and `Count`. Create the rows on both sides first (so they have primary keys); the handle links them, it never cascade-saves a graph. `Attach`, `Replace` and the function `orm.Attach` check this before they write anything: a nil owner or target, or one whose key is still zero, is an error naming the association (and the target's position), and no target in the call is linked (`Replace` leaves the existing links in place).

```go
tags := orm.NewRepo[Tag](db)
goTag := Tag{Name: "golang"}
dbTag := Tag{Name: "databases"}
tags.Create(ctx, &goTag)
tags.Create(ctx, &dbTag)

rel, _ := orm.AssociationOf[Post, Tag](db, &p1, "Tags")
rel.Attach(ctx, &goTag, &dbTag) // link both tags to p1
n, _ := rel.Count(ctx)          // 2
rel.Detach(ctx, &goTag)         // unlink one (the tag row stays)
rel.Replace(ctx, &dbTag)        // the set becomes exactly {dbTag}
rel.Clear(ctx)                  // unlink all
```

`Detach` and `Clear` remove links and never delete a target row, whatever the relation kind. Deleting the rows themselves is `Repo.Delete`.

The relation kinds behave as you'd expect:

- **Many-to-many** — `Attach` inserts junction rows (idempotent: re-linking an existing pair is a no-op that raises no error, so it is safe inside a transaction), `Detach` removes them, `Clear` removes every link for this owner. The target rows are never touched.
- **Has-many** — `Attach` points each target's foreign key at the owner; `Detach` and `Clear` set that foreign key back to `NULL` (so the column must be nullable). They never delete target rows — removing the rows themselves is a `Repo.Delete`, stated explicitly.
- **Has-one** — the same foreign-key path as has-many, but to-one: `Replace(target)` is the natural setter (it detaches the previous target and points the new one at the owner), `Clear` detaches it, and `Count` is 0 or 1.
- **Polymorphic has-many / has-one** — as above, but `Attach` also stamps the owner-type column, and `Detach` / `Clear` / `Count` are scoped to it, so writes for one owner type never touch another's rows.

`Replace` detaches the targets that aren't in the list and links the missing ones. A target that is linked and stays is not written: the other columns of its join-table row keep their values, and a has-many foreign key may be `NOT NULL` as long as no child has to be detached. The database compares the keys, so under a case-insensitive collation `"Go"` in the list keeps the link to `"go"`. Without targets, `Replace` is `Clear`.

It is atomic: on a `*liteorm.DB` it runs in one transaction, so if a link is rejected the original ones stay in place, and the target structs as they were. Inside your own transaction it runs on that transaction, and your commit or rollback decides. `Replace` calls for one owner take turns, and the set of the last one remains: on a backend with row locks each begins by locking links of the owner, for which a Postgres role needs `UPDATE` on that table. For an owner without links there is nothing to lock, so two calls at once may leave the targets of both. MySQL and SQL Server may fail one of several calls at once with `liteorm.ErrDeadlock`, SQL Server also an `Attach` to a many-to-many; [`TransactionRetry`](transactions.md) runs it again.

For has-many and has-one, each target's row that is written gets the current time in its [`autoupdatetime`](declaring-models.md#timestamp-stamping) columns, as with an `Update`, and so does its struct. A row that `Replace` leaves alone keeps its time.

A write that takes several statements runs in one transaction on a `*liteorm.DB` too, so a link the database rejects leaves none of the others: an `Attach` or a many-to-many `Detach` over more targets than one statement can bind, and each has-many or has-one `Detach`, which may also read rows after it has written. On SQL Server a many-to-many `Attach` inserts each link with its own statement, so there too several targets run in a transaction.

Every write and `Count` needs an owner: a nil owner is an error, and so is a nil target, named by its position, returned before anything is written. `Attach` and `Replace` also reject an owner or target with a zero key, since linking one that was never created would point rows at nothing.

`Attach` writes the foreign key back into the in-memory target structs for has-many and has-one, whether the field is a plain key, a pointer or a `sql.Null` type, so a later `Update` of the same struct keeps the link. `Detach` clears it there. A target whose row belongs to another owner is left alone, and its struct gets the foreign key of the row, so that updating the struct doesn't take the row from that owner. When you roll back your own transaction, the structs keep what the call gave them: read the rows again before you save one. A foreign-key field whose type cannot hold the owner's key is an error before anything is written. To refresh the owner's field after any write, call `orm.Load` with the same field name. `Count` does not count soft-deleted targets, but `Clear`, `Detach` and `Replace` detach soft-deleted targets too, since they act on links rather than on live rows. Belongs-to is a single foreign key on the owner, not managed here — set that field and `Update` the owner instead; `AssociationOf` returns an error for it.

The functions `orm.Attach` and `orm.Detach` are the many-to-many case in one call, without a handle (its methods are built on them); reach for `AssociationOf` for the full surface.

## Where to next

- [The orm front-end](orm.md) — models, tags, the repository.
- [Hooks](hooks.md) — run logic around writes that touch related data.
- [Transactions](transactions.md) — attach links and create related rows atomically.
