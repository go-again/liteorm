# Conventions

LiteORM's [orm front-end](orm.md) leans on convention so a plain struct maps to a table with no ceremony — but every convention is one you can reason about, and every one has an explicit override. There's no silent pluralization, no lazy loading, and an inference that can't be made is a hard error naming both sides rather than a best-effort guess. This page lists the mapping rules and how to override each.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## Column naming

A field without an explicit column name gets the snake_case of its Go name. LiteORM's own (native) snake_case keeps a run of capitals together as one word: `AuthorID` → `author_id`, `CreatedAt` → `created_at`, `TLSMode` → `tlsmode`, `APIKey` → `apikey`. Name a column explicitly with the first token of its `orm` tag (`orm:"tls_mode"`).

gorm splits such runs differently (`TLSMode` → `tls_mode`, `APIKey` → `api_key`, `HTTPSPort` → `http_s_port`, `HAProxyHTTPSRule` → `ha_proxy_http_s_rule`, where native naming writes `haproxy_httpsrule`). Two rules keep gorm databases readable:

- A **field that carries a `gorm:"..."` tag** without a `column:` key is named exactly as gorm names it (``TLSMode string `gorm:"not null"` `` → `tls_mode`), whatever the naming strategy, also when an `orm` or `db` tag beside it names no column (`orm:",notnull"`). The rule is per field: an untagged field next to it, or in a struct it embeds, still gets the active strategy's name.
- `orm.UseNamingStrategy(orm.GormNaming)`, called once at startup, applies gorm's rules to every field of every model, including gorm's plural table names (below) and gorm's `idx_<table>_<column>` names for unnamed indexes. `orm.NativeNaming` is the default.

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

A field named `ID` (column `id`) is the primary key by convention. Every single-column integer primary key — the conventional `ID` or a field you tag `pk` — is auto-increment unless you tag it `noauto`: the database assigns it and `Create` reads the generated value back into your struct. Override:

| I want… | Do this |
| --- | --- |
| a different field as the key | tag it `orm:",pk"` (or `orm:"code,pk"` to name its column too); an integer key is still auto-increment |
| auto-increment on a key that isn't an integer type | tag it `orm:",pk,autoincrement"` |
| a caller-assigned integer key (no auto-increment) | tag it `orm:",pk,noauto"` (gorm's `primaryKey;autoIncrement:false` means the same) |
| a key spanning several columns | tag each field `orm:",pk"` — see [composite keys](composite-keys.md) |

The leading comma matters: the first token of an `orm` tag is always the column name, and a misplaced option such as `orm:"pk,autoincrement"` is rejected (see [the tag grammar](declaring-models.md#the-tag-grammar)).

A field that is the key only by its `id` name joins a key another field declares with an `orm` or `db` tag: `ID int64` beside ``Code string `orm:"code,pk"` `` is a composite `(id, code)` key. Beside a field that is a key through a gorm `primaryKey`, it is an ordinary column instead, as gorm reads the model: `ID int64` beside ``Code string `gorm:"primaryKey"` `` keys the table on `code` alone, and `id` is written like any other column. Tag the `id` field `pk` (in either tag) to keep it in the key.

A composite key is never auto-increment: its parts are yours to assign. `Schema.PK` is the single-key convenience (nil for a composite key); `Schema.PKs` is always the full, ordered list.

## Foreign-key naming

For an [association](associations.md), the foreign key is inferred by convention as `<type>_id`, on whichever side owns the key: a belongs-to puts `<target>_id` on the owner (`Post.Author` → `author_id` on `Post`), and a has-many or has-one puts `<owner>_id` on the target (`Author.Posts` → `author_id` on `Post`).

The two namings can disagree on that name for an acronym type, because gorm names the key as if it were a field `<Type>ID`: for `GPU` gorm's key is `gp_uid`, native naming's is `gpu_id`; for `ALBSnippet` they are `alb_snippet_id` and `albsnippet_id`. Under the default strategy LiteORM computes both candidates and uses whichever one the key-holding model has a field for. Neither present is a hard error naming both; both present is an ambiguity error naming both, so pick one with `fk:`. Under `GormNaming` only gorm's candidate is considered. Override with tags on the relation field:

```go
type Post struct {
	ID       int64
	WriterID int64   `orm:"writer_id"`
	EditorID int64   `orm:"editor_id"`
	Author   *Author `orm:"fk:writer_id"`               // FK column is writer_id, not author_id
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

`autocreatetime` and `autoupdatetime` opt a time field (`time.Time`, `sql.NullTime`, `sql.Null[time.Time]`, `*time.Time`) or an integer field into automatic stamping — created-time on `Create`, updated-time on `Create`, `Update`, a soft `Delete` and `Restore` ([stamping rules](declaring-models.md#timestamp-stamping)). An integer field holds the Unix time in seconds, or in milliseconds or nanoseconds with `autocreatetime:milli` / `autocreatetime:nano`. Under `NativeNaming` these are explicit tags, not name-based magic; a field named `CreatedAt` does nothing special until you tag it:

```go
CreatedAt time.Time `orm:"created_at,autocreatetime"`
UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
```

Under `GormNaming`, as in gorm, an untagged `CreatedAt` is stamped on create and an untagged `UpdatedAt` on create and update, when the field is a time or an integer; `autocreatetime:false` (or `autoupdatetime:false`) opts such a field out. A gorm tag opts out only with `false` or an empty value (`autoCreateTime:false`, `autoCreateTime:`), as in gorm: `autoCreateTime:0` or `autoCreateTime:off` stamps.

## Where to next

- [Declaring models](declaring-models.md) — the full tag grammar these conventions sit under.
- [Composite keys](composite-keys.md) — keys spanning more than one column.
- [Associations](associations.md) — the foreign-key inference in practice.
- [Soft delete](soft-delete.md) — what the `soft_delete` tag turns on.
- [Migrations](migrations.md) — how AutoMigrate emits the schema these rules describe.
