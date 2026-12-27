# Conventions

LiteORM's [orm front-end](orm.md) leans on convention so a plain struct maps to a table with no ceremony — but every convention is one you can reason about, and every one has an explicit override. There's no silent pluralization, no lazy loading, and an inference that can't be made is a hard error naming both sides rather than a best-effort guess. This page lists the mapping rules and how to override each.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Column naming

A field without an explicit column name gets the snake_case of its Go name. LiteORM's own (native) snake_case keeps a run of capitals together as one word: `AuthorID` → `author_id`, `CreatedAt` → `created_at`, `TLSMode` → `tlsmode`, `APIKey` → `apikey`. Name a column explicitly with the first token of its `orm` tag (`orm:"tls_mode"`).

gorm splits such runs differently (`TLSMode` → `tls_mode`, `APIKey` → `api_key`, `HTTPSPort` → `http_s_port`, `HAProxyHTTPSRule` → `ha_proxy_http_s_rule`, where native naming writes `haproxy_httpsrule`). Two rules keep gorm databases readable:

- A **field that carries a `gorm:"..."` tag** without a `column:` key is named exactly as gorm names it (``TLSMode string `gorm:"not null"` `` → `tls_mode`), whatever the naming strategy, also when an `orm` or `db` tag beside it names no column (`orm:",notnull"`). The rule is per field: an untagged field next to it, or in a struct it embeds, still gets the active strategy's name.
- `orm.UseNamingStrategy(orm.GormNaming)`, called once at startup, applies gorm's rules to every field of every model, including gorm's plural table names (below) and gorm's `idx_<table>_<column>` names for unnamed indexes ([shortened](indexes-constraints.md#long-index-names) as gorm does) and `fk_<table>_<field>` names for [foreign key constraints](indexes-constraints.md#the-constraints-name). `orm.NativeNaming` is the default.

So a model written for gorm, carried over unchanged, needs `GormNaming` (or an explicit name on each untagged field whose gorm name differs, and a `TableName()` on each model, since table names stay native) to read the columns gorm created. The [gorm porter](codegen.md#the-gorm-porter) writes these names out for the types in the source you port.

| I want… | Do this |
| --- | --- |
| one column named exactly | put the name first in its tag: `orm:"tls_mode"` |
| gorm's names for every model | `orm.UseNamingStrategy(orm.GormNaming)` once at startup |

`AutoMigrate` won't add a column that is the other naming of a column the table already has. If the model resolves `TLSMode` to `tlsmode` and the table has `tls_mode` (or the reverse), it returns an error naming the field and both columns, before running any DDL on that table, so a strategy that doesn't match the database can't silently add an empty duplicate column. `GenerateMigration` reports the same case as a comment instead of an `ADD COLUMN`. A live column that another field of the model already maps to is not a collision: if `Legacy` is tagged `orm:"tls_mode"`, a `TLSMode` field resolving to `tlsmode` is simply a new column.

## Table naming

By default the table name is the snake_case of the type name — `Post` maps to `post`, `UserProfile` to `user_profile`. LiteORM does *not* pluralize by default. Override, from most specific to least:

| I want… | Do this |
| --- | --- |
| one type's table name set exactly | give it a `TableName() string` method |
| gorm's exact table names (`ALBSnippet` → `alb_snippets`, `Person` → `people`) | call `orm.UseNamingStrategy(orm.GormNaming)` once at startup |
| plurals of the native snake_case (`Post` → `posts`) | call `orm.UseNamingStrategy(orm.NativePluralNaming)` once at startup |
| an irregular plural the pluralizer misses | `orm.RegisterPlural("quiz", "quizzes")` |

```go
func (Post) TableName() string { return "posts" } // always wins
```

A per-type `TableName()` always beats the process-wide setting. The table name follows the naming strategy only, never gorm tags, so a gorm model under the default strategy needs a `TableName()` (the [gorm porter](codegen.md#the-gorm-porter) writes them) or `GormNaming`. `NativePluralNaming` pluralizes the native snake_case and is not gorm-exact (`ALBSnippet` → `albsnippets`, where gorm has `alb_snippets`). The strategy applies to the `orm` and `query` front-ends (they share the naming resolver), so set it once before any model is used; it prints as `native`, `native-plural` or `gorm`. `RegisterPlural` inflects only the last snake_case segment under native naming, so register the bare word (`person`, which also covers `blog_person`); under `GormNaming` a registered word extends gorm's irregular plurals and matches the end of the table name.

## Primary keys and auto-increment

A field named `ID` (column `id`) is the primary key by convention. Every single-column integer primary key — the conventional `ID` or a field you tag `pk` — is auto-increment unless you tag it `noauto`: the database assigns it, whatever value the field holds, and `Create` reads the generated value back into your struct. Override:

| I want… | Do this |
| --- | --- |
| a different field as the key | tag it `orm:",pk"` (or `orm:"code,pk"` to name its column too); an integer key is still auto-increment |
| auto-increment on a key that isn't an integer type | tag it `orm:",pk,autoincrement"` |
| a caller-assigned integer key (no auto-increment) | tag it `orm:",pk,noauto"` (gorm's `primaryKey;autoIncrement:false` means the same) |
| a key the database assigns only when you leave it zero | tag it `orm:",pk,omitzero"`; a model with gorm tags means this without the option, see [setting the key of a new row](#setting-the-key-of-a-new-row) |
| a number the database counts up beside the key | tag that field `orm:",autoincrement"` — see [a counter outside the key](#a-counter-outside-the-key) |
| a key spanning several columns | tag each field `orm:",pk"` — see [composite keys](composite-keys.md) |

The leading comma matters: the first token of an `orm` tag is always the column name, and a misplaced option such as `orm:"pk,autoincrement"` is rejected (see [the tag grammar](declaring-models.md#the-tag-grammar)).

A field that is the key only by its `id` name joins a key another field declares with an `orm` or `db` tag: `ID int64` beside ``Code string `orm:"code,pk"` `` is a composite `(id, code)` key. Beside a field that is a key through a gorm `primaryKey`, it is an ordinary column instead, as gorm reads the model: `ID int64` beside ``Code string `gorm:"primaryKey"` `` keys the table on `code` alone, and `id` is written like any other column. Tag the `id` field `pk` (in either tag) to keep it in the key.

The `ID` of a [struct embedded with a prefix](declaring-models.md#embedded-structs) isn't named `id` in the model's table, so beside any other key it is an ordinary column: `ID int64` beside ``Author Author `orm:"embedded,embeddedprefix:author_"` `` keys the table on `id` alone. Tag that field `pk` to have it in the key. It is the key by its name only in a model that has no other.

The parts of a composite key are yours to assign, whatever their types, except one that is tagged `autoincrement`, which the database [generates when it isn't set](composite-keys.md#a-part-the-database-generates). `Schema.PK` is the single-key convenience (nil for a composite key); `Schema.PKs` is always the full, ordered list.

### Setting the key of a new row

By default an insert ignores the value of an auto-increment key: `Create(ctx, &User{ID: 5})` stores the row under the next key the database assigns, and the struct gets that key. To keep the keys of rows you import, seed or restore, tag the key `omitzero`. The database then assigns the key when the field is zero, and an insert writes a key that is set:

```go
type User struct {
	ID   int64 `orm:"id,pk,omitzero"`
	Name string
}

err = users.Create(ctx, &User{ID: 5, Name: "Ann"}) // stored as 5
err = users.Create(ctx, &u)                        // u.ID is 0: the database assigns it
```

**A model written for gorm works this way without the option**, since gorm writes a key that is set:

- A key with a gorm tag of its own does, unless the tag has `omitzero:false`.
- A key with an `orm` or `db` tag goes by that tag alone: without `omitzero` it is never written.
- A key with none of these tags, a bare `ID uint`, is written when another column of the model has a gorm tag. Any gorm tag on a column counts, whatever it says: a type, an index, a permission such as `<-:create`, or `-:migration`. A column of an embedded struct counts like the model's own. A field that `gorm:"-"` skips is no column and doesn't count, nor does a tag beside an `orm` tag, which hides it, nor one on an association or on the field of an embedded struct.

So a bare `ID` in a model without gorm tags is never written.

- It covers every insert of either front-end: `Create`, `CreateInBatches`, `CreateWithRelations`, `Upsert`, `UpsertInBatches`, `CreateIfAbsent`, `CreateInBatchesIfAbsent`, and `FirstOrCreate` and `Save` when they insert, and `Insert`, `InsertMany`, `Upsert`, `UpsertMany`, `InsertIfAbsent` and `InsertManyIfAbsent` of the [`query`](query-writing.md) package. `Save` of a set key that no row has inserts the row, as for a caller-assigned key, where it is `liteorm.ErrNoRows` for a key only the database assigns. `Omit("ID")` leaves the key to the database for one call.
- A batch can mix set and zero keys. Each run of rows of one kind is a statement of its own, and the batch is still all or nothing.
- An `Upsert` can name the key as its conflict column. When a set key meets a conflict on another column, the row keeps its own key and the struct gets it. A key that isn't auto-increment stays as it is in both (see [upserts](crud.md#save-upsert-and-find-or-create)).
- **On Postgres a key you set doesn't advance the table's sequence**, so a later generated key can collide with it (`liteorm.ErrUnique`). After writing keys of your own, move the sequence past them: `SELECT setval(pg_get_serial_sequence('user', 'id'), (SELECT MAX(id) FROM "user"))`. SQLite, MySQL, MariaDB and SQL Server continue after the largest key by themselves.
- On SQL Server the insert runs between `SET IDENTITY_INSERT ... ON` and `OFF` in one batch, which needs the `ALTER` permission on the table. Nothing of the setting is left on the connection, also when the insert fails. The server allows one table at a time, so an insert fails in a session where you switched the setting on for another table yourself.

### A counter outside the key

A field that isn't the key can be `autoincrement` too:

```go
type Ticket struct {
	Ref   string `orm:"ref,pk,size:20"`
	No    int64  `orm:"no,autoincrement"`
	Title string
}

err = tickets.Create(ctx, &Ticket{Ref: "a"})         // the database assigns No, and the struct gets it
err = tickets.Create(ctx, &Ticket{Ref: "b", No: 90}) // stored as 90
```

- An insert of either front-end stores a value that is set, and leaves 0 (or a nil pointer, or one to 0) to the database. The field gets the value as other [defaults of the server](declaring-models.md#zero-values-and-defaults) do: not from the batches of the `query` package, and on MySQL and MariaDB not from any batch. To have the database assign every value, tag the field `readonly` as well.
- `Update` and `Save` write the field when it is set. One that is 0 keeps the row's number, so a struct you build by hand doesn't clear it. `Updates(ctx, &v, "no")` and `Select("no")` write what the field holds, also 0. An `Upsert` without `DoUpdate` follows the rule of `Update`.
- **SQL Server can't change such a column.** `Update`, `Save` and the default columns of an `Upsert` leave it out there, whatever the field holds, and naming it returns the server's error.
- **SQLite generates nothing but the primary key.** The column is a plain one there, and an insert whose field isn't set is an error that names the field.
- MySQL, MariaDB and SQL Server allow one auto-increment column in a table, so there the key can't be one as well: tag an integer key `noauto`. MySQL and MariaDB want an index on the column, which `AutoMigrate` creates with it and `Diff` doesn't report.
- On a table made without `AutoMigrate`, whose column may be a plain one, a value that is set is stored. One that isn't is an error when the column is `NOT NULL`; a nullable column gets NULL, except on SQLite, where it is an error too.

## Foreign-key naming

For an [association](associations.md), the foreign key is inferred from a name, on whichever side owns the key. LiteORM looks for these, in order, and the first that exists is the key:

1. For a single-model field, `<field>_id` on the owner: `Post.Author` → `author_id` on `Post`, a belongs-to.
2. For a single-model field, `<target type>_id` on the owner: `Post.Writer *Author` → `author_id` on `Post`, a belongs-to. It is an error when another belongs-to of the model joins on that column too.
3. `<owner type>_id` on the target: `Author.Posts` → `author_id` on `Post`, a has-many for a slice and a has-one for a single model.

No key is an error that names what was looked for. A key the tag names is always the one used. A relation field with a `gorm:` tag, and every relation under `GormNaming`, follows [gorm's rules](associations.md#relations-read-as-gorm-reads-them) first, which look for a has-one before a belongs-to.

The two namings can disagree on that name for an acronym type, because gorm names the key as if it were a field `<Name>ID`: for `GPU` gorm's key is `gp_uid`, native naming's is `gpu_id`; for `ALBSnippet` they are `alb_snippet_id` and `albsnippet_id`. Under the default strategy LiteORM computes both candidates and uses whichever one the key-holding model has a field for. Neither present is a hard error naming both; both present is an ambiguity error naming both, so pick one with `fk:`. Under `GormNaming` only gorm's candidate is considered. Override with tags on the relation field:

```go
type Post struct {
	ID       int64
	WriterID int64   `orm:"writer_id"`
	EditorID int64   `orm:"editor_id"`
	Author   *Author `orm:"fk:writer_id"` // FK column is writer_id, not author_id
	Editor   *Author                      // editor_id, found by the field's name
}
```

`fk:` names the foreign-key column, `references:` names the referenced key column. The referenced column defaults to the target's primary key. (These tags are read against whichever side owns the key.)

## Soft-delete column detection

A model becomes soft-delete-aware when it has a field tagged `soft_delete` — conventionally a `sql.NullTime` named `DeletedAt`:

```go
DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
```

There is no naming magic here — the tag is the switch, so the column can be called anything. (A field of type `gorm.DeletedAt` is one [without the tag](soft-delete.md#opting-in).) Its presence turns `Delete` into an `UPDATE`, excludes deleted rows from reads by default, and makes `AutoMigrate` build unique indexes as partial indexes scoped to live rows, unless one says [`includedeleted`](soft-delete.md#keeping-the-value-of-a-deleted-row-taken). To make a model *not* soft-delete-aware, leave the tag off. The full behavior — the tri-state read scopes, `ForceDelete`, `Restore` — is in [soft delete](soft-delete.md).

## Timestamp columns

`autocreatetime` and `autoupdatetime` opt a time field (`time.Time`, `sql.NullTime`, `sql.Null[time.Time]`, a type of your own defined over one of them, or a pointer to one) or an integer field into automatic stamping — created-time on `Create`, updated-time on `Create`, `Update`, a soft `Delete` and `Restore`; on `Create` a value you set is kept ([stamping rules](declaring-models.md#timestamp-stamping)). An integer field holds the Unix time in seconds, or in milliseconds or nanoseconds with `autocreatetime:milli` / `autocreatetime:nano`. Under `NativeNaming` these are explicit tags, not name-based magic; a field named `CreatedAt` does nothing special until you tag it:

```go
CreatedAt time.Time `orm:"created_at,autocreatetime"`
UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
```

Under `GormNaming` an untagged `CreatedAt` is stamped on create and an untagged `UpdatedAt` on create and update, when the field is a time or an integer; `autocreatetime:false` (or `autoupdatetime:false`) opts such a field out (a `gorm:` tag opts out in [fewer ways](from-gorm.md#how-gorm-tags-are-read)).

## Where to next

- [Declaring models](declaring-models.md) — the full tag grammar these conventions sit under.
- [Composite keys](composite-keys.md) — keys spanning more than one column.
- [Associations](associations.md) — the foreign-key inference in practice.
- [Soft delete](soft-delete.md) — what the `soft_delete` tag turns on.
- [Migrations](migrations.md) — how AutoMigrate emits the schema these rules describe.
