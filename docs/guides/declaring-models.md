# Declaring models

A model is an exported Go struct: LiteORM's [orm front-end](orm.md) maps its fields to columns from the field types and `orm:"..."` (or `gorm:"..."`) struct tags. This page is the reference for that mapping — the tag grammar, embedded structs, and how the table name is chosen. For the specifics of composite keys, naming conventions, and indexes, follow the links at the end.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## A struct is a table

Each exported scalar field becomes a column; the field's Go type picks the SQL type via the dialect (the [column types](../reference/dialects.md#column-types) reference lists them per backend). Relation fields (a struct, pointer-to-struct, or slice of another model) are not columns — they're [associations](associations.md), resolved separately. A map, or a slice of anything else but bytes, needs a [codec](field-codecs.md). With no tag, the column name is the snake_case of the field name, so `AuthorID` maps to `author_id` and `CreatedAt` to `created_at`. A run of capitals stays one word (`TLSMode` → `tlsmode`) unless the field itself carries a `gorm:` tag or the gorm naming strategy is on, which give gorm's `tls_mode` — see [column naming](conventions.md#column-naming).

```go
import (
	"database/sql"
	"time"

	"liteorm.org/orm"
)

type Post struct {
	ID        int64
	AuthorID  int64        `orm:"author_id"`
	Title     string
	Slug      string       `orm:"slug,unique"`
	Views     int64
	CreatedAt time.Time    `orm:"created_at,autocreatetime"`
	UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (Post) TableName() string { return "posts" }
```

An unexported field is ignored, except an anonymous embed of an unexported struct type, which flattens like any [embed](#embedded-structs). To skip an exported field, tag it `orm:"-"` (or `db:"-"`, or gorm's `-` / `-:all`). gorm's `-:migration` keeps the field as a [`nomigrate`](#the-tag-grammar) column, and any other gorm ignore value, an empty one (`-:`) included, leaves the field as it is, as gorm reads it.

## The tag grammar

An `orm` tag is a comma-separated list: the first token is the column name (leave it empty to keep the snake_case default and still pass options, e.g. `orm:",unique"`), and the rest are options. Gorm tags use the `;`-separated `key:value` form and are read natively, so an existing gorm model needs no changes.

A field can carry more than one of the `db`, `orm` and `gorm` tags. Its column name and key come from the first of them present, in that order: a `db` tag names the column, takes only `pk`, `autoincrement`, `noauto` and `codec:` (any other option is a model error naming the model, field and option, reported before anything runs), and wins over the others. The schema options — `notnull`, indexes, defaults, `nomigrate` and the rest below — come from the `orm` tag, or from the `gorm` tag when the field has no `orm` tag. A `db` or `orm` tag that names no column falls back to the `gorm` tag's name, as [conventions](conventions.md#column-naming) describes.

An option given twice in one tag takes its last value, in any of its spellings (`codec:` and `serializer:` are one option, as are `pk` and `primarykey`): `orm:"c,size:10,size:20"` is 20 characters, and `orm:"c,pk,pk:false"` is no key. The same holds in a `db` tag and, as in gorm, in a `gorm` tag; index declarations are the exception, since each `index` or `uniqueindex` entry declares an index of its own (the bare `unique` flag takes its last value like any other option).

An option LiteORM doesn't know is an error naming the model, the field and the option, so `orm:"name,uniq"` fails schema resolution instead of being ignored. That holds for the `orm` tag of a column, an embed and a relation alike; a `gorm` tag stays lenient, since gorm has many options LiteORM doesn't model.

Because the first token is always the name, an option in that position is a mistake that would silently name the column after it, so resolving the model fails instead — in `AutoMigrate`, the `orm` repository and the `query` builder alike, before any SQL runs. A field `ID int64` tagged `orm:"pk,autoincrement"` gets:

```
orm: model T: field ID: the first orm tag token is the column name; did you mean orm:"id,pk,autoincrement"? (for a column named "pk", write orm:"column:pk,autoincrement")
```

The check covers a first token that is a bare flag option (`pk`, `primarykey`, `auto`, `autoincrement`, `noauto`, `notnull`, `unique`, `uniqueindex`, `index`, `soft_delete`, `autocreatetime`, `autoupdatetime`, `readonly`, `writeonly`, `embedded`) and one containing `:` (`orm:"type:text"`). A bare value option (`type`, `default`, `size`, `check`, `codec`) is a legitimate column name, so `orm:"type"` names a column `type`. For a column genuinely named like a flag, use the `column:` form, as in a gorm tag: `orm:"column:index"` or `orm:"column:pk,notnull"`.

| Tag option | Effect |
| --- | --- |
| `col_name` (first token) | override the column name |
| `column:col_name` | the column name, spelled as an option — for a name that is also an option (`orm:"column:index"`); give it as the first token or after an empty one |
| `pk` | primary key |
| `autoincrement` | auto-increment the key |
| `noauto` | suppress the auto-increment a bare integer PK gets by convention |
| `unique` | unique constraint / index on the column |
| `notnull` | `NOT NULL` |
| `default:X` | column default `X` |
| `size:N` | text length on the dialects that size text columns (MySQL, SQL Server), 255 when absent; `size:max` or a negative size is text with no limit (`LONGTEXT`, `NVARCHAR(MAX)`); any other value that is not an integer is a schema error, in a gorm tag too. A size past the longest the sized type holds takes the text type that holds it: over 4000 is `NVARCHAR(MAX)` on SQL Server, and on MySQL over 16383 (a utf8mb4 `VARCHAR`'s limit) is `MEDIUMTEXT`, over 4194303 `LONGTEXT`. The `VARCHAR` columns of a MySQL row share a 65,535-byte limit, so several long ones may need `size:max` |
| `type:T` | explicit SQL column type, overriding the dialect default |
| `check:EXPR` | a `CHECK` constraint |
| `index` | index the column (`index:name` for an explicit index name; fields sharing a name form one composite index, ordered by `index:name:priority`) |
| `uniqueindex` | unique index on the column (`uniqueindex:name[:priority]` for a named, possibly composite, unique index) |
| `autocreatetime` | stamp to now on Create (`autocreatetime:milli` / `:nano` on an integer field: the Unix time in milliseconds / nanoseconds) |
| `autoupdatetime` | stamp to now on Create, Update, soft Delete and Restore (`autoupdatetime:milli` / `:nano` as for `autocreatetime`) |
| `soft_delete` | mark the soft-delete timestamp column, a `sql.NullTime`, `*time.Time` or `sql.Null[time.Time]` field (see [soft delete](soft-delete.md)) |
| `codec:name` | run the field through a registered [field codec](field-codecs.md); a struct, `*struct` or `[]struct` field with a codec is one column, never an association |
| `readonly` | included in reads, excluded from INSERT/UPDATE |
| `writeonly` | written but never read: the column is left out of the SELECT list, so a read leaves the field at its zero value (the column can still be filtered on) |
| `nomigrate` | a column `AutoMigrate` never creates — read and written as usual, for a column managed outside it (a generated column, one owned by another tool); `Diff` and `GenerateMigration` never add, drop or retype it. gorm's `-:migration` means the same. It can't be the primary key or the soft-delete column, or carry an index; a [large-object](large-objects.md) field or a [search index](sqlite-search.md) over it works once the column exists |
| `embedded` | flatten an embedded struct's columns into this table (alias `embed`) |
| `embeddedprefix:p` | prefix the flattened columns of an embed, anonymous or named (alias `prefix:p`) |
| `m2m:join_table` | many-to-many through the named junction (see [associations](associations.md)) |
| `joinfk:col` | on an `m2m` field, the junction column that references this model (default `<owner_type>_id`; gorm `joinForeignKey`) |
| `joinref:col` | on an `m2m` field, the junction column that references the target model (default `<target_type>_id`; gorm `joinReferences`) |
| `fk:Field` | override the inferred foreign-key column |
| `references:Field` | override the referenced key column |
| `-` | skip this field — not a column, an embed or an association |

A flag option takes an optional value. In an `orm` or `db` tag, `false`, `off`, `no` or `0` turns it off, as if it weren't there. A `gorm` tag reads the value as gorm does: a bare key sets the flag, and so does any value but an empty one and `false` (in any letter case), so `autoCreateTime:0` stamps and `notNull:off` is `NOT NULL`, while `primaryKey:` and `primaryKey:false` are no key. Its `index` and `uniqueIndex` entries likewise declare no index when the last `index` entry and the last `uniqueIndex` entry are each empty (`index:`), and an index's `unique` option makes it unique for any value but an empty one. `gorm:"primaryKey;autoIncrement:false"` is therefore a caller-assigned integer key, like `orm:"id,pk,noauto"`, and `orm:"id,pk:false"` is an `id` column that isn't the key. `embedded` is the exception: as in gorm, its presence alone counts.

A `check:` or `default:` value that contains a comma must use the gorm tag form (`gorm:"check:price > 0"`), because the `orm` tag splits on commas. In a gorm tag, `\;` is a literal `;` inside a value rather than a separator: `default:'a\;b'`, written `` `gorm:"default:'a\\;b'"` `` in Go source. A gorm check may name its constraint, `check:positive_price,price > 0`: the expression after the name becomes the column's `CHECK`, which is declared unnamed.

A gorm tag's read and write permissions mean what they mean to gorm. `->` makes a field read-only and `->:false` also unread; `<-` makes it writable again, and `<-:create` or `<-:update` writes it only on Create (including the insert of `Save` and `Upsert`) or only on Update; an `Upsert` conflict leaves a create-only column alone. `<-:false` is read-only. So `->:false;<-` is write-only, while `->:false` alone is neither read nor written, though still migrated. A field that is not read is left out of the SELECT list, so a read leaves it at its zero value; it can still be filtered on, ordered by and plucked by name. The `orm` tag's `readonly` and `writeonly` drop writing and reading. Both front-ends honour these permissions: `query.Repo` writes the same columns the `orm` repository does, leaving a field that is not creatable out of `Insert`, `InsertMany` and `Upsert`, and one that is not updatable out of `Update` and an upsert's update.

### Timestamp stamping

`autocreatetime` and `autoupdatetime` work with time fields (`time.Time`, `sql.NullTime`, `sql.Null[time.Time]`, `*time.Time`) and integer fields (any `int` or `uint` type, or a pointer to one). The `orm` repository stamps them with the current time; the `query` builder never does. A time field holds the time in UTC. An integer field holds the Unix time in seconds, or, with the `milli` or `nano` value (`autocreatetime:milli`, `autoupdatetime:nano`, gorm's `autoCreateTime:milli` alike), in milliseconds or nanoseconds; a field with both options takes the `autocreatetime` unit on create. Seconds need an integer of at least 32 bits, milliseconds and nanoseconds one of 64 bits. Any other field type, a unit on a time field, a narrower integer, or an `orm` tag value other than a flag value, `milli` or `nano` is a schema error.

Under `GormNaming`, a `CreatedAt` field without an `autocreatetime` option is stamped as if it had one, and so is an `UpdatedAt` field without an `autoupdatetime` option, when the field is a time or an integer (in seconds) — the names gorm stamps. An explicit option wins: `autocreatetime:false` opts the field out (in a gorm tag `autoCreateTime:false` or `autoCreateTime:`; `autoCreateTime:0` stamps, as in gorm). `NativeNaming` stamps only tagged fields.

- An `autocreatetime` field is stamped on every insert — `Create`, `CreateInBatches`, `Upsert`, and the insert path of `Save` and `FirstOrCreate` — but only when it is still zero (a zero `time.Time`, an invalid `sql.NullTime` or `sql.Null[time.Time]`, a zero integer, a nil pointer), so a value you set yourself is kept.
- An `autoupdatetime` field is stamped on every insert and every update (`Update`, `Updates`, the update path of `Save`), overwriting its value, and also on a soft `Delete` and on `Restore`, which are `UPDATE`s.
- Stamping happens after the `Before*` [hooks](hooks.md) run and before the row is encoded, so a `BeforeCreate` hook that sets the created time keeps it, while an updated time a hook sets is overwritten.
- The field is stamped in memory either way, but under a `Select` [write scope](crud.md#partial-writes-updates-select-omit) its column is written only when you name it.
- `Upsert` updates every written column on a conflict by default, `created_at` included; narrow it with `DoUpdate` to keep the original created time.

The index and constraint options (`unique`, `index`, `notnull`, `check`, foreign keys) are covered in depth, with composite and partial indexes, in [indexes & constraints](indexes-constraints.md).

## Embedded structs

An anonymous embed, or a named field tagged `embedded`, flattens the inner struct's columns into the outer table rather than becoming a relation. Use `embeddedprefix:` (alias `prefix:`, gorm `embeddedPrefix:`; every spelling works in either tag) to prefix the flattened columns — on an anonymous embed too, as in ``Timestamps `orm:",prefix:row_"` `` — and to disambiguate columns when you embed the same shape twice:

```go
type Timestamps struct {
	CreatedAt time.Time `orm:"created_at,autocreatetime"`
	UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
}

type Address struct {
	Line1 string
	City  string
}

type Order struct {
	ID         int64
	Timestamps           // anonymous embed → created_at, updated_at
	Shipping   Address `orm:"embedded,embeddedprefix:ship_"` // → ship_line1, ship_city
	Billing    Address `orm:"embedded,embeddedprefix:bill_"` // → bill_line1, bill_city
}
```

An anonymous embed of an unexported struct type flattens its exported fields the same way, so a shared `type base struct{ ID int64; CreatedAt time.Time }` embedded as `base` gives `id` and `created_at`. An embedded pointer to an unexported struct type (`*base`) is skipped: its fields can't be reached through a nil pointer.

An embed may be a pointer (`*Timestamps`). When it is nil, its columns read and write as their zero values, except that a write stamping an `autocreatetime` or `autoupdatetime` field inside it first allocates the embed, so the timestamp is written.

Every field maps to its own column: two fields that resolve to one column name, in any letter case — an outer field shadowing a promoted one, two explicit tags naming the same column, or an embed prefix that lands on an existing column — are a schema error naming both fields, reported before anything runs.

A named struct field *without* the `embedded` tag is treated as an association, not an embed. A struct field with a [codec](field-codecs.md) (`codec:json`) is one column, embedded or not. An embed tagged `-` (`orm:"-"`, `db:"-"`, gorm `-`) is skipped entirely: none of its columns are mapped.

## The table name

By default the table name is the snake_case of the type name — `Post` maps to `post`, not `posts` (there is no silent pluralization). A `TableName() string` method on the type always wins:

```go
func (Post) TableName() string { return "posts" }
```

A table name is one identifier: a schema-qualified name such as `audit.events` is not supported (it is quoted as a single name), so put the tables of another schema on a connection whose default schema it is.

To opt into plurals process-wide, call `orm.UseNamingStrategy(orm.NativePluralNaming)` once at startup (and `orm.RegisterPlural` for irregulars); for gorm's exact table names (`ALBSnippet` → `alb_snippets`) use `orm.UseNamingStrategy(orm.GormNaming)` instead. A per-type `TableName()` still takes precedence. The naming rules — and how to override each — are detailed in [conventions](conventions.md).

## Where to next

- [Conventions](conventions.md) — table naming, primary-key and foreign-key inference, and their overrides.
- [Composite keys](composite-keys.md) — tagging more than one field `pk`.
- [Indexes & constraints](indexes-constraints.md) — `unique`, `index`, `check`, and foreign keys in depth.
- [Field codecs](field-codecs.md) — transform a field on the way to and from the column.
- [CRUD with the Repo](crud.md) — reading and writing your models.
- [Associations](associations.md) — the relation fields this page skips.
