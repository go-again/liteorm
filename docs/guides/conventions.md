# Conventions

LiteORM's [orm front-end](orm.md) leans on convention so a plain struct maps to a table with no ceremony — but every convention is one you can reason about, and every one has an explicit override. There's no silent pluralization, no lazy loading, and an inference that can't be made is a hard error naming both sides rather than a best-effort guess. This page lists the mapping rules and how to override each.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Column naming

A field without an explicit column name gets the snake_case of its Go name. LiteORM's own (native) snake_case keeps a run of capitals together as one word: `AuthorID` → `author_id`, `CreatedAt` → `created_at`, `TLSMode` → `tlsmode`, `APIKey` → `apikey`. Name a column explicitly with the first token of its `orm` tag (`orm:"tls_mode"`).

gorm splits such runs differently (`TLSMode` → `tls_mode`, `APIKey` → `api_key`, `HTTPSPort` → `http_s_port`). Two rules keep gorm databases readable:

- A **gorm-tagged model** — one where any field, its own or an embedded struct's, carries a `gorm:"..."` tag — always names its untagged columns and infers its relation keys exactly as gorm does, whatever the naming strategy. A model written for gorm therefore reads the columns gorm created.
- `orm.UseNamingStrategy(orm.GormNaming)`, called once at startup, applies gorm's rules to every model, including gorm's plural table names (below). `orm.NativeNaming` is the default.

| I want… | Do this |
| --- | --- |
| one column named exactly | put the name first in its tag: `orm:"tls_mode"` |
| gorm's names for every model | `orm.UseNamingStrategy(orm.GormNaming)` once at startup |

`AutoMigrate` won't add a column that is the other naming of a column the table already has. If the model resolves `TLSMode` to `tlsmode` and the table has `tls_mode` (or the reverse), it returns an error naming the field and both columns, before running any DDL on that table, so a strategy that doesn't match the database can't silently add an empty duplicate column. `GenerateMigration` reports the same case as a comment instead of an `ADD COLUMN`.

## Table naming

By default the table name is the snake_case of the type name — `Post` maps to `post`, `UserProfile` to `user_profile`. LiteORM does *not* pluralize by default. Override, from most specific to least:

| I want… | Do this |
| --- | --- |
| one type's table name set exactly | give it a `TableName() string` method |
| gorm's exact table names (`ALBSnippet` → `alb_snippets`, `Person` → `people`) | call `orm.UseNamingStrategy(orm.GormNaming)` once at startup |
| plurals of the native snake_case (`Post` → `posts`) | call `orm.UsePluralTableNames(true)` once at startup |
| an irregular plural the pluralizer misses | `orm.RegisterPlural("quiz", "quizzes")` |

```go
func (Post) TableName() string { return "posts" } // always wins
```

A per-type `TableName()` always beats the process-wide setting. The table name follows the naming strategy only, not a model's gorm tags, so a gorm-tagged model under the default strategy needs a `TableName()` (the [gorm porter](codegen.md#the-gorm-porter) writes them) or `GormNaming`. `UsePluralTableNames` pluralizes the native snake_case and is not gorm-exact (`ALBSnippet` → `albsnippets`, where gorm has `alb_snippets`); it has no effect under `GormNaming`. Both settings apply to the `orm` and `query` front-ends (they share the naming resolver), so call them once before any model is used. `RegisterPlural` inflects only the last snake_case segment under native naming, so register the bare word (`person`, which also covers `blog_person`); under `GormNaming` a registered word extends gorm's irregular plurals and matches the end of the table name.

## Primary keys and auto-increment

A field named `ID` (column `id`) is the primary key by convention. An integer primary key is treated as auto-increment — the database assigns it and `Create` reads the generated value back into your struct. Override:

| I want… | Do this |
| --- | --- |
| a different field as the key | tag it `orm:",pk"` (or `orm:"code,pk"` to name its column too) |
| force auto-increment on a key | tag it `orm:",pk,autoincrement"` |
| a caller-assigned integer key (no auto-increment) | tag it `orm:",pk,noauto"` |
| a key spanning several columns | tag each field `orm:",pk"` — see [composite keys](composite-keys.md) |

The leading comma matters: the first token of an `orm` tag is always the column name, and a misplaced option such as `orm:"pk,autoincrement"` is rejected (see [the tag grammar](declaring-models.md#the-tag-grammar)).

A composite key is never auto-increment: its parts are yours to assign. `Schema.PK` is the single-key convenience (nil for a composite key); `Schema.PKs` is always the full, ordered list.

## Foreign-key naming

For an [association](associations.md), the foreign key is inferred by convention as `<type>_id` in snake_case — under the naming of the model that holds the key, so a gorm-tagged `HAProxyHTTPSRule` belonging to `ALBSnippet` looks for `alb_snippet_id`, as gorm named it — on whichever side owns the key — a belongs-to puts `<target>_id` on the owner (`Post.Author` → `author_id` on `Post`), and a has-many or has-one puts `<owner>_id` on the target (`Author.Posts` → `author_id` on `Post`). A key that can't be found is a hard error naming the column it looked for. Override with tags on the relation field:

```go
type Post struct {
	ID       int64
	Author   *Author `orm:"fk:writer_id"`             // FK column is writer_id, not author_id
	Editor   *Author `orm:"fk:editor_id,references:ID"` // and the key it references
}
```

`fk:` names the foreign-key column, `references:` names the referenced key column. The referenced column defaults to the target's primary key. (These tags are read against whichever side owns the key.)

## Soft-delete column detection

A model becomes soft-delete-aware when it has a field tagged `soft_delete` — conventionally a `sql.NullTime` named `DeletedAt`:

```go
DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
```

There is no naming magic here — the tag is the switch, so the column can be called anything. Its presence turns `Delete` into an `UPDATE`, excludes deleted rows from reads by default, and makes `AutoMigrate` build unique indexes as partial indexes scoped to live rows. To make a model *not* soft-delete-aware, leave the tag off. The full behavior — the tri-state read scopes, `ForceDelete`, `Restore` — is in [soft delete](soft-delete.md).

## Timestamp columns

`autocreatetime` and `autoupdatetime` opt a `time.Time`, `sql.NullTime`, or `*time.Time` field into automatic stamping — created-time on `Create`, updated-time on `Create` and `Update`. These are explicit tags, not name-based magic; a field named `CreatedAt` does nothing special until you tag it:

```go
CreatedAt time.Time `orm:"created_at,autocreatetime"`
UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
```

## Where to next

- [Declaring models](declaring-models.md) — the full tag grammar these conventions sit under.
- [Composite keys](composite-keys.md) — keys spanning more than one column.
- [Associations](associations.md) — the foreign-key inference in practice.
- [Soft delete](soft-delete.md) — what the `soft_delete` tag turns on.
- [Migrations](migrations.md) — how AutoMigrate emits the schema these rules describe.
