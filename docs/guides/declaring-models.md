# Declaring models

A model is an exported Go struct: LiteORM's [orm front-end](orm.md) maps its fields to columns from the field types and `orm:"..."` (or `gorm:"..."`) struct tags. This page is the reference for that mapping — the tag grammar, embedded structs, and how the table name is chosen. For the specifics of composite keys, naming conventions, and indexes, follow the links at the end.

For exhaustive API detail, see the reference at [pkg.go.dev/liteorm.org/orm](https://pkg.go.dev/liteorm.org/orm).

## A struct is a table

Each exported scalar field becomes a column; the field's Go type picks the SQL type via the dialect (the [column types](../reference/dialects.md#column-types) reference lists them per backend). Relation fields (a struct, pointer-to-struct, or slice of another model) are not columns — they're [associations](associations.md), resolved separately; [a struct field's tag](#struct-fields-column-or-association) can make it a column instead. A map, a slice of anything else but bytes, or a fixed-size array such as `[3]int` or `[16]byte` needs a [codec](field-codecs.md); on Postgres a slice or fixed-size array may also map to a native array column, a `[16]byte` to a `uuid` column, and a `netip.Addr`, `netip.Prefix` or `net.IPNet` to a [network-address column](postgres.md#network-address-fields). With no tag, the column name is the snake_case of the field name, so `AuthorID` maps to `author_id` and `CreatedAt` to `created_at`. A run of capitals stays one word (`TLSMode` → `tlsmode`) unless the field itself carries a `gorm:` tag or `orm.GormNaming` is on, which give `tls_mode` — see [column naming](conventions.md#column-naming).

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
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}

func (Post) TableName() string { return "posts" }
```

An unexported field is ignored, except an anonymous embed of an unexported struct type, which flattens like any [embed](#embedded-structs). To skip an exported field, tag it `orm:"-"` (or `db:"-"`, or `gorm:"-"`).

A field reads a `NULL` only when its Go type can hold one: a pointer, a slice, a map, a `sql.Null` type or another `Scanner`. A byte slice of any type, `[]byte`, `net.IP`, `net.HardwareAddr`, `json.RawMessage` or a `type Blob []byte` of your own, reads `NULL` as the nil slice on every backend. A `NULL` in the column of a plain `string`, `int64`, `bool` or `time.Time` is an error, and so is one in the column of a struct or another plain value stored through a [codec](field-codecs.md#notes), so "unknown" is never mistaken for a value. A column is nullable unless its field is tagged `notnull` (or is a key), so for a column whose rows may hold `NULL`, existing rows of a table that gains the column included, use `*bool` or `sql.NullBool`, or give the field `notnull` and a `default:`. On a database whose `NULL`s mean nothing to the program, [`liteorm.WithNullAsZero`](../reference/configuration.md#withnullaszero) reads them as zero values.

A `bool` field also reads a column that isn't a boolean, which old databases often have. A number is true when it is not zero, a `BIT(1)` or a byte of 0 or 1 likewise, and text is read as Go's `strconv.ParseBool` does: `t`, `T`, `TRUE`, `true`, `True` and `1` are true, the same forms of false and `0` are false. Any other text, an empty one included, is an error that quotes it.

## The type of a column

[`AutoMigrate`](migrations.md) picks the SQL type of a column from the first of these that says something:

1. the field's `type:` option;
2. its [codec](field-codecs.md), by what the codec stores;
3. a `ColumnTypes` method on the field's Go type (see [below](#a-type-that-names-its-column));
4. what the type's `Value` method returns, for a type that implements `driver.Valuer`: an amount of money kept in a struct whose `Value` returns an `int64` gets an integer column, and an integer type whose `Value` returns `"high"` a text column;
5. the Go type itself, by the [table of column types](../reference/dialects.md#column-types).

To learn what `Value` returns, LiteORM calls it on the zero value, once in the life of the process and before the first statement on the model. When that gives `nil`, an error or a panic, as for a type whose zero value stands for `NULL`, it calls it once more on a value filled with ones: a `Valid` field set to true, a number 1, the text `1`, an array of ones, the bytes `{}`. `Value` should therefore not depend on more than its receiver, and always return the same kind of value. When neither call tells, a `GormDataType` method that returns `bool`, `int`, `uint`, `float`, `string`, `time` or `bytes` does, and else the kind of the Go type; a type defined over `time.Time` or `sql.NullTime` then has a time column. Five things are particular:

- Bytes that read as text are text, such as the JSON a struct returns from `Value`. A type that is a `[]byte` itself, such as one over `json.RawMessage`, is binary unless `Value` returns a `string`.
- Text made from a slice, a map or a `[]byte`, and the text a struct returns as bytes, can be of any length, so on MySQL, MariaDB and SQL Server the column is `LONGTEXT` or `NVARCHAR(MAX)`, except in a key or an index, where it holds 255 characters; `size:` sets another limit. A `string` returned by any other type, such as a decimal or a UUID, is 255 characters.
- A type that holds a calendar date, by a `GormDataType` of `date` or the `DateValue` method of the pgx types, has a `DATE` column. In a column with a zone its day could change on the way back.
- A type whose `Scan` can't read back what its `Value` returns keeps a text column if that is what its own kind gives, since a text column hands every value back as text.
- An auto-increment key is an integer column whatever `Value` returns.

A `Value` method on the pointer receiver counts for a field that is a pointer: `database/sql` doesn't call it for a plain one.

A table that exists keeps its columns; `Diff` reports one whose type isn't what the model gives now, and [a generated migration](migrations.md) can change it. Reading and writing work on the old column as far as the database converts the value.

### A type that names its column

A Go type can name the column its values belong in, for each database:

```go
type Tags []string // with Value and Scan methods that write and read JSON

func (Tags) ColumnTypes() dialect.ColumnTypes {
	return dialect.ColumnTypes{Postgres: "JSONB", MySQL: "JSON"}
}
```

A database that isn't named, here SQLite and SQL Server, gets the column LiteORM picks. `MySQL` counts for MariaDB too. The method counts for a field of the type, of a pointer to it and of a `sql.Null` of it, and a `type:` option or a codec on the field wins. `dialect.ColumnTyper` is the interface.

## Struct fields: column or association

A field whose type is a struct, a pointer to one or a slice of them is read by its type and its tag:

| The field | What it is |
| --- | --- |
| a `time.Time`, or a type that implements `sql.Scanner` or `driver.Valuer` (`sql.NullTime`, a UUID type) | a column |
| a `netip.Addr`, `netip.Prefix` or `net.IPNet` | a column, [on Postgres](postgres.md#network-address-fields); elsewhere it needs a codec, such as [`codec:text`](field-codecs.md#types-with-a-text-form) |
| has a [codec](field-codecs.md) (`orm:"meta,codec:json"`, `gorm:"serializer:json"`) | a column |
| an anonymous embed, or tagged `embedded` | [flattened](#embedded-structs) into the table's columns |
| its tag has a relation option (`fk:`, `references:`, `m2m:`, `polymorphic:`, `constraint:`, `ondelete:`, `onupdate:` and their gorm spellings) | an [association](associations.md) |
| a slice of one of the types in the first two rows (`[]sql.NullString`, `[]time.Time`) | a column, like [any other slice](postgres.md#array-operators): an array on Postgres; elsewhere it needs a codec |
| its tag names a column (`db:"at"`, `orm:"at,notnull"`, `gorm:"column:at"`) or has a column option (`orm:",notnull"`, `gorm:"type:datetime"`) | a column |
| anything else | an [association](associations.md) |

The first row that fits decides, except that an anonymous embed whose tag names a column or has a column option, with no `embedded`, prefix or relation option, is that column.

The column options are `pk`, `autoincrement`, `noauto`, `notnull`, `unique`, `uniqueindex`, `index`, `softdelete`, `default:`, `omitzero`, `type:`, `size:`, `check:`, `autocreatetime` and `autoupdatetime`, in any spelling an `orm` or `gorm` tag takes; one that is turned off (`notnull:false`) or lacks its value (`type:`) doesn't count. The [permissions](#read-and-write-permissions) (`readonly`, `writeonly`, `->`, `<-`) and `nomigrate` (gorm `-:migration`) say nothing about which of the two a field is, so an association keeps them.

A column of a struct type that implements neither `sql.Scanner` nor `driver.Valuer` can't be read or written, so every use of such a model is an error naming the field and its type. Give the field a codec, use a type of the database driver's that scans the column (see [SQL Server's date and time types](../reference/dialects.md#sql-server-date-and-time-types)), or, when it is meant as an association, drop the column name and the column options from its tag. The struct you give [`query.Raw`](query-raw.md) is no model, and the driver decides what it can scan there: pgx reads a `jsonb` column into a plain struct, for example, while the other drivers return an error.

## The tag grammar

An `orm` tag is a comma-separated list: the first token is the column name (leave it empty to keep the snake_case default and still pass options, e.g. `orm:",unique"`), and the rest are options. A `gorm:"..."` tag uses the `;`-separated `key:value` form and its own spellings (`primaryKey`, `foreignKey`, `many2many`, `serializer`) and is read natively; [how a gorm tag is read](from-gorm.md#how-gorm-tags-are-read) covers where its values mean something else than here.

A field can carry more than one of the `db`, `orm` and `gorm` tags. Its column name and key come from the first of them present, in that order: a `db` tag names the column, takes only `pk`, `autoincrement`, `noauto` and `codec:` (any other option is a model error naming the model, field and option, reported before anything runs), and wins over the others. The schema options — `notnull`, indexes, defaults, `nomigrate` and the rest below — come from the `orm` tag, or from the `gorm` tag when the field has no `orm` tag. A `db` or `orm` tag that names no column falls back to the `gorm` tag's name, as [conventions](conventions.md#column-naming) describes.

An option given twice in one tag takes its last value, in any of its spellings (`codec:` and `serializer:` are one option, as are `pk` and `primarykey`): `orm:"c,size:10,size:20"` is 20 characters, and `orm:"c,pk,pk:false"` is no key. The same holds in a `db` and a `gorm` tag; index declarations are the exception, since each `index` or `uniqueindex` entry declares an index of its own (the bare `unique` flag takes its last value like any other option).

An option LiteORM doesn't know is an error naming the model, the field and the option, so `orm:"name,uniq"` fails instead of being ignored, before anything is sent. That holds for the `orm` tag of a column, an embed and a relation alike; a `gorm` tag stays lenient.

Both front-ends refuse a model for that, for an `omitzero` [with nothing to store](#zero-values-and-defaults), for an `autocreatetime` or `autoupdatetime` with a value it doesn't have, and for [two fields with one column](#embedded-structs), with the same words after `orm:` or `liteorm:`. The `query` builder does so for reads and writes of the model, but leaves to `orm` what it has no use for: an index option, a `size:` that is no number, a `constraint:` on a column, and an unknown option of a field that a [relation option](#struct-fields-column-or-association) makes an association. A struct that only takes a result, as with `query.Raw` and `query.Into`, isn't checked for any of this.

Because the first token is always the name, an option in that position is a mistake that would silently name the column after it, so resolving the model fails instead — in `AutoMigrate`, the `orm` repository and the `query` builder alike, before any SQL runs. A field `ID int64` tagged `orm:"pk,autoincrement"` gets:

```
orm: model T: field ID: the first orm tag token is the column name; did you mean orm:"id,pk,autoincrement"? (for a column named "pk", write orm:"column:pk,autoincrement")
```

The check covers a first token that is a bare flag option (`pk`, `primarykey`, `auto`, `autoincrement`, `noauto`, `notnull`, `unique`, `uniqueindex`, `index`, `softdelete`, `omitzero`, `autocreatetime`, `autoupdatetime`, `readonly`, `writeonly`, `embedded`, `nomigrate`) and one containing `:` (`orm:"type:text"`). A bare value option (`type`, `default`, `size`, `check`, `codec`) is a legitimate column name, so `orm:"type"` names a column `type`. For a column genuinely named like a flag, use the `column:` form: `orm:"column:index"` or `orm:"column:pk,notnull"`.

| Tag option | Effect |
| --- | --- |
| **Any field** | |
| `col_name` (first token) | override the column name |
| `column:col_name` | the column name, spelled as an option — for a name that is also an option (`orm:"column:index"`); give it as the first token or after an empty one |
| `-` (first token) | skip this field — not a column, an embed or an association |
| **Keys** ([conventions](conventions.md#primary-keys-and-auto-increment), [composite keys](composite-keys.md)) | |
| `pk` (or `primarykey`) | primary key; on several fields, a composite one |
| `autoincrement` (or `auto`) | the database counts the column up: the key, a part of one, or [another column](conventions.md#a-counter-outside-the-key) |
| `noauto` | suppress the auto-increment a bare integer PK gets by convention |
| **Column definition** ([indexes & constraints](indexes-constraints.md)) | |
| `type:T` | explicit SQL column type, overriding the [dialect default](../reference/dialects.md#column-types). On SQL Server it also decides how values are bound: declare `datetime`, `smalldatetime`, `date`, `time`, `datetimeoffset`, `varchar(n)`, `char(n)` or `text` for a column of that type, whether or not `AutoMigrate` created it (see [declared types on SQL Server](../reference/dialects.md#declared-types-on-sql-server)). On SQLite `date` [stores the date alone](../reference/dialects.md#times). On MySQL and MariaDB `bigint unsigned` lets a `uint64` field take numbers above `math.MaxInt64`, which are refused for any other column. Three names are kinds of value and not SQL types: `type:bytes`, `type:string` and `type:uint` give the column the type a `[]byte`, a `string` or an unsigned integer field has on each backend (see [a string stored as bytes](#a-string-stored-as-bytes)) |
| `size:N` | text length on the dialects that size text columns (MySQL, SQL Server), 255 when absent, except that a [codec](field-codecs.md) that stores text has no limit outside a key or an index; `size:max` or a negative size is text with no limit (`LONGTEXT`, `NVARCHAR(MAX)`); any other value that is not an integer is a schema error, in a gorm tag too. A size past the longest the sized type holds takes the text type that holds it: over 4000 is `NVARCHAR(MAX)` on SQL Server, and on MySQL over 16383 (a utf8mb4 `VARCHAR`'s limit) is `MEDIUMTEXT`, over 4194303 `LONGTEXT`. The `VARCHAR` columns of a MySQL row share a 65,535-byte limit, so several long ones may need `size:max`. On a `[]byte` field, or one with a codec that stores bytes, `size:N` is the length in bytes: the column is a `VARBINARY(N)`, which can be a key or an index column. Without a size, or with `size:max`, it is a `LONGBLOB` or `VARBINARY(MAX)`. Over 8000 it is `VARBINARY(MAX)` on SQL Server, and on MySQL over 65,532 it is `BLOB`, over 65,535 `MEDIUMBLOB`, over 16,777,215 `LONGBLOB`; `VARBINARY` columns count toward the same row limit |
| `notnull` | `NOT NULL` |
| `default:X` | column default `X` |
| `omitzero` | an insert stores the column's default when the field holds its zero value (see [zero values and defaults](#zero-values-and-defaults)); on for every `default:` in a gorm tag. On a single auto-increment key it needs no `default:` and means that an insert writes a key that is set (see [setting the key of a new row](conventions.md#setting-the-key-of-a-new-row)); on for a key with a gorm tag, and for an untagged key beside a gorm-tagged column |
| `check:EXPR` | a `CHECK` constraint |
| `unique` | unique constraint / index on the column |
| `index` | index the column (`index:name` for an explicit index name; fields sharing a name form one [composite index](indexes-constraints.md#composite-indexes), ordered by `index:name:priority`); a last `:desc` makes the column [descending](indexes-constraints.md#descending-columns), as in `index:name:desc` or `index::desc`, a `:nullsfirst` or `:nullslast` after that chooses the [place of `NULL`s](indexes-constraints.md#choosing-the-place-of-nulls) on Postgres, and a last `:length=<n>` limits the index to a [prefix of the value](indexes-constraints.md#prefix-lengths) on MySQL |
| `uniqueindex` | unique index on the column (`uniqueindex:name[:priority][:desc][:nullsfirst\|:nullslast][:length=n]` for a named, possibly composite, unique index); on a [soft-delete](soft-delete.md) model a last `:includedeleted` makes it cover the [deleted rows too](soft-delete.md#keeping-the-value-of-a-deleted-row-taken) |
| `nomigrate` | a column `AutoMigrate` never creates — read and written as usual, for a column managed outside it (a generated column, one owned by another tool); `Diff` and `GenerateMigration` never add, drop or retype it. It can't be the primary key or the soft-delete column, or carry an index; a [large-object](large-objects.md) field or a [search index](sqlite-search.md) over it works once the column exists |
| **Reading and writing** | |
| `autocreatetime` | stamp to now on Create (`autocreatetime:milli` / `:nano` on an integer field: the Unix time in milliseconds / nanoseconds); see [timestamp stamping](#timestamp-stamping) |
| `autoupdatetime` | stamp to now on Create when zero, and on every Update, soft Delete and Restore (`autoupdatetime:milli` / `:nano` as for `autocreatetime`) |
| `softdelete`, `soft_delete` | mark the soft-delete timestamp column, a `sql.NullTime`, `*time.Time` or `sql.Null[time.Time]` field (see [soft delete](soft-delete.md)) |
| `codec:name` | run the field through a registered [field codec](field-codecs.md); a struct, `*struct` or `[]struct` field with a codec is one column, never an association, and a slice or map field other than `[]byte` needs one to be a column, except a slice on Postgres, which is an array column |
| `tz:NAME` | the column holds local time of the zone `NAME`, an IANA name such as `America/Chicago`; see [a column in another time zone](#a-column-in-another-time-zone) |
| `readonly` | included in reads, excluded from INSERT/UPDATE; an insert [reads its value back](#columns-the-database-computes) |
| `writeonly` | written but never read: the column is left out of the SELECT list, so a read leaves the field at its zero value (the column can still be filtered on) |
| `->`, `<-` | finer read and write [permissions](#read-and-write-permissions): `<-:create` writes the column on insert only, `<-:update` on update only |
| **Embedded structs** ([below](#embedded-structs)) | |
| `embedded` (or `embed`) | flatten an embedded struct's columns into this table |
| `embeddedprefix:p` (or `prefix:p`) | prefix the flattened columns of an embed, anonymous or named |
| **Relation fields** ([associations](associations.md)) | |
| `fk:col` | [override](associations.md#overriding-the-inferred-keys) the inferred foreign-key column, given as a column or Go field name |
| `references:col` (or `ref:col`) | override the referenced key column; on an `m2m` field the target's, where `fk:` names the owner's |
| `constraint:fk` | emit a `FOREIGN KEY` constraint for this relation (see [foreign keys are opt-in](indexes-constraints.md#foreign-keys-are-opt-in)); `constraint:-` emits none even with `orm.WithForeignKeys()` |
| `ondelete:a`, `onupdate:a` | emit the constraint with an [action](indexes-constraints.md#what-happens-to-the-referring-rows): `cascade`, `set null`, `set default`, `restrict` or `no action` |
| `m2m:join_table` | [many-to-many](associations.md#many-to-many) through the named junction |
| `joinfk:col` | on an `m2m` field, the junction column that references this model (default `<owner_type>_id`) |
| `joinref:col` | on an `m2m` field, the junction column that references the target model (default `<target_type>_id`, or `<field>_id` in the singular when the model refers to itself) |
| `polymorphic:Name` (or `poly:Name`) | a [polymorphic](associations.md#polymorphic-has-many--has-one) has-many or has-one: the target's `<name>_id` and `<name>_type` columns name the owner |
| `polymorphicid:col` | on a `polymorphic` field, override the owner-id column |
| `polymorphictype:col` | on a `polymorphic` field, override the owner-type column; with `polymorphicid` it makes the field polymorphic on its own |
| `polymorphicvalue:v` | on a `polymorphic` field, the owner-type value written for this model (default: its table name) |

Three SQLite features have a struct tag of their own beside `orm`, whose value is a `;`-separated list of `key=value` options:

| Tag | Effect |
| --- | --- |
| `lob:"chunk=1m;compress=better;dedup"` | on an `orm.LOB` field: the chunk size, compression level and deduplication of its [large objects](large-objects.md#declare-the-field) |
| `vec:"dim=384;metric=cosine"` | on a `[]float32` field: a [vector search index](sqlite-search.md#declaring-indexes-method-or-tags) (also `encoding`, `table` and `sync`) |
| `fts:"tokenize=porter unicode61"` (or `fts5:`) | on a text field: a [full-text search index](sqlite-search.md#declaring-indexes-method-or-tags) (also `detail`, `prefix`, `weights`, `table`, `sync`, `external` and `contentless`) |

A flag option takes an optional value: `false`, `off`, `no` or `0` turns it off, as if it weren't there, so `orm:"id,pk:false"` is an `id` column that isn't the key. `embedded` is the exception: its presence alone counts. A `constraint:` option likewise counts whatever its value, apart from `-`.

A `check:` or `default:` value that contains a comma must use the gorm tag form (`gorm:"check:price > 0"`), because the `orm` tag splits on commas. In a gorm tag, `\;` is a literal `;` inside a value rather than a separator: `default:'a\;b'`, written `` `gorm:"default:'a\\;b'"` `` in Go source. A check in a gorm tag may name its constraint, `check:positive_price,price > 0`: the expression after the name becomes the column's `CHECK`, which is declared unnamed.

### Read and write permissions

`readonly` drops writing and `writeonly` drops reading. The permission options `->` and `<-`, valid in an `orm` and a `gorm` tag alike, are finer:

| Option | Read | Written on insert | Written on update |
| --- | --- | --- | --- |
| `->` | yes | no | no |
| `->:false` | no | no | no |
| `<-` | yes | yes | yes |
| `<-:create` | yes | yes | no |
| `<-:update` | yes | no | yes |
| `<-:false` | yes | no | no |

The two combine: `->:false` with `<-` is write-only. An insert includes those of `Save` and `Upsert`, and an `Upsert` conflict leaves a create-only column alone. A field that is neither read nor written is still migrated.

A field that is not read is left out of the SELECT list, so a read leaves it at its zero value; it can still be filtered on, ordered by and plucked by name. Both front-ends honor these permissions: `query.Repo` writes the same columns the `orm` repository does, leaving a field that is not creatable out of `Insert`, `InsertMany` and `Upsert`, and one that is not updatable out of `Update` and an upsert's update. `query.Update`, which names its columns, [refuses one](query-writing.md#multi-row-update-and-delete) that is not updatable.

### Columns the database computes

Tag the field of a generated column, of a `ROWVERSION`, or of a column that a trigger fills `readonly` (or `->`). Writes leave it out, and a single-row insert sets the field to what the database computed, in the same statement:

```go
type Line struct {
	ID    int64
	Qty   int64
	Price int64
	Total int64 `orm:"total,readonly"` // GENERATED ALWAYS AS (qty * price) STORED
}

line := Line{Qty: 3, Price: 5}
err := orm.NewRepo[Line](db).Create(ctx, &line) // line.Total is 15
```

- That is so on Postgres, SQLite and SQL Server, for `Create`, `CreateIfAbsent`, `Upsert`, and `Save` and `FirstOrCreate` when they insert, and for `Insert`, `InsertIfAbsent` and `Upsert` of the `query` front-end. A NULL sets the field to its zero value.
- `CreateMany` does it for a model with an auto-increment key, whose rows it can tell apart.
- **MySQL and MariaDB don't return the row**, so there the field keeps what it held. `Get` the row when you need the value. That is also the way after an `Update`, which reads nothing back on any database.
- An `AFTER` trigger runs too late for its value to be returned.
- With `nomigrate` (or `-:migration`) the field isn't read back, since the table may not have the column: it can stand for a value that only some of your own queries select. When the table has it, add `default:(-)`.
- SQL Server refuses to return a computed column that calls a function without `SCHEMABINDING`, and the insert fails with its error 4186. Tag such a field `nomigrate` as well.

### Zero values and defaults

An insert writes every field as it is, the zero value included: `Active: false` is stored as false whatever `default:` says, and the default is for rows written by others. With `omitzero` a zero value stands for "not set", so an insert stores the default instead and the field holds the stored value afterward:

```go
type Account struct {
	ID     int64
	Active bool   `orm:"active,default:'1',omitzero"`                // false is stored as true
	Role   string `orm:"role,default:member,omitzero"`               // "" is stored as "member"
	Token  string `orm:"token,default:(gen_random_uuid()),omitzero"` // computed by the server
	Email  string `gorm:"default:null"`                              // "" is stored as NULL
}
```

**In a gorm tag every non-empty `default:` works this way**, as it does in gorm. Add `omitzero:false` to the gorm tag to store zero values as they are.

- The rule covers every insert, for the columns it writes: `Create`, `CreateIfAbsent`, `Upsert`, their batch forms, and `Save` and `FirstOrCreate` when they insert, and `Insert`, `InsertMany`, `Upsert`, `UpsertMany`, `InsertIfAbsent` and `InsertManyIfAbsent` of the `query` front-end. An update stores the zero value.
- A field that must be able to store its zero value beside a default needs a type that tells the two apart. A pointer or a `sql.Null` type takes the default only when it is nil or invalid; `new(false)` is stored as false.
- A constant default is written by the insert itself. An expression, a time or date, or the default of a field with a codec is the server's to compute: the column is left out of the `INSERT` and its value read back, through `RETURNING` or `OUTPUT` in the same statement, on MySQL and MariaDB with a `SELECT` by the primary key after it. There `CreateMany` doesn't read such values back, as it doesn't the generated keys, and neither does an insert whose key the server computes with a default. `InsertMany` and the batch upserts read nothing back on any backend: their elements get the constant defaults only.
- `default:(-)` stands for a default that the model doesn't describe, one that a migration of your own or a trigger gives the column. `AutoMigrate` creates and adds the column without a default, and with `omitzero` an insert leaves it out and reads it back like the default of an expression.
- The default of a time column may be a date or a date and time as it stands, `default:2024-01-31` or `default:2024-01-31 12:30:00`. It is quoted in the DDL.
- `default:null` stores NULL. Reading that NULL into a plain `string` or number is an error, as for [any NULL](#a-struct-is-a-table) without `WithNullAsZero`, so make the field a pointer if the rows are read back. Only an insert does this: an `Update` or `Save` of the whole struct stores `""` or `0`, so a second row with `""` fails on a unique index that let any number of `NULL`s in. Write the other columns with `UpdateOnly`, and clear this one with [`query.Update` and `ToNull()`](query-writing.md#multi-row-update-and-delete).
- A zero primary key with a server default (`gorm:"primaryKey;default:gen_random_uuid()"`) gets the generated key. An auto-increment key needs no `default:` for that: see [setting the key of a new row](conventions.md#setting-the-key-of-a-new-row).
- The `orm` front-end stamps an `autocreatetime` or `autoupdatetime` field first, so its default is never used there. The `query` front-end doesn't stamp, so a zero one takes its default.
- In a batch, consecutive rows that leave out the same columns share an `INSERT`; the batch stays all or nothing.
- An `Upsert` that updates a row leaves a column out of the update when the insert left it to the server, unless `DoUpdate` names it. A zero conflict column left to the server can't conflict, so the row is inserted.

### Timestamp stamping

`autocreatetime` and `autoupdatetime` work with time fields (`time.Time`, `sql.NullTime`, `sql.Null[time.Time]`, a type of your own defined over one of them such as `type LocalTime time.Time`, a struct that embeds a `time.Time` and nothing else and has a `Scan` method, or a pointer to any of these) and integer fields (any `int` or `uint` type, or a pointer to one). The `orm` repository stamps them with the current time; the `query` builder never does. A time field holds the time in UTC, or as the clock set with [`liteorm.WithClock`](../reference/configuration.md#withclock) returns it. Where the field declares a [column type](#the-tag-grammar) that keeps fewer digits (`type:datetime(3)`, a gorm tag's `precision:3`, a type of your own with [`ColumnTypes`](#the-type-of-a-column)), the stamp is cut to what the column holds, as is the time of a soft delete. The struct then says what the row does, and `Where("updated_at = ?", v.UpdatedAt)`, an optimistic lock, finds it. On SQL Server a `DATETIME` or `SMALLDATETIME` column needs [`Eq`](../reference/dialects.md#declared-types-on-sql-server) for that. Declare the type the column has: `type:datetime` on MySQL is whole seconds, also over a `DATETIME(6)` column. A time you set yourself is not cut, nor is a stamp without a declared type, for a `DATE` or `TIME` column, or on SQLite, which keeps all digits. An integer field holds the Unix time in seconds, or, with the `milli` or `nano` value (`autocreatetime:milli`, `autoupdatetime:nano`), in milliseconds or nanoseconds; a field with both options takes the `autocreatetime` unit on create. Seconds need an integer of at least 32 bits, milliseconds and nanoseconds one of 64 bits. Any other field type, a unit on a time field, a narrower integer, or an `orm` tag value other than a flag value, `milli` or `nano` is a schema error.

Under `GormNaming`, a `CreatedAt` field without an `autocreatetime` option is stamped as if it had one, and so is an `UpdatedAt` field without an `autoupdatetime` option, when the field is a time or an integer (in seconds). A type of your own defined over a time (`type LocalTime time.Time`), or a struct around one with a `Scan` method (`struct{ time.Time }`), counts as one, also when its `Value` stores it as a number or as text; it does not when a `GormDataType` method of the type returns anything but `time`, `int` or `uint`, such as `date`. An explicit option wins: `autocreatetime:false` opts the field out. `NativeNaming` stamps only tagged fields.

- An `autocreatetime` field is stamped on every insert — `Create`, `CreateMany`, `CreateIfAbsent`, `CreateManyIfAbsent`, `CreateWithRelations`, `Upsert`, `UpsertMany`, and the insert path of `Save` and `FirstOrCreate` — but only when it is still zero (a zero `time.Time`, an invalid `sql.NullTime` or `sql.Null[time.Time]`, a zero integer, a nil pointer), so a value you set yourself is kept.
- An `autoupdatetime` field is stamped on every insert by the same rule, so an import or a copy keeps the times you set. Every update (`Update`, `UpdateOnly`, the update path of `Save`) stamps it whatever it holds, and so do a soft `Delete` and `Restore`, which are `UPDATE`s, and the [association writes](associations.md) that set the foreign key of a row.
- An `Upsert` or `UpsertMany` that updates an existing row stamps the row's `autoupdatetime` column too, also when the struct holds another time: the row gets the current time, the struct keeps its own. To store the struct's time, assign it: `.Set(updated.ToRaw("?", updated.Proposed()))` with `updated := query.Col[time.Time]("updated_at")`.
- `Save` of a struct with a set key stamps the update time whether it updates the row or inserts one. With a zero key it is a `Create`, which keeps a time that is set, as the insert of `FirstOrCreate` does.
- Stamping happens after the `Before*` [hooks](hooks.md) run and before the row is encoded, so on an insert a time that a hook sets is kept, while on an update an updated time a hook sets is overwritten.
- The field is stamped in memory either way, but under an `Only` [write scope](crud.md#partial-writes-updateonly-only-omit) its column is written only when you name it.
- An `Upsert`, of the repository or of the `query` builder, that updates an existing row leaves its `autocreatetime` columns alone, so the row keeps the time it was created. Name the column in `DoUpdate` to overwrite it. One that is `autoupdatetime` too is updated.

### A column in another time zone

A column without a zone, such as SQL Server's `DATETIME2` or MySQL's `DATETIME`, holds a date and a time of day, and LiteORM reads and writes it [as UTC](../reference/dialects.md#times). When another application fills one with local time, name the zone on the field:

```go
type Shift struct {
	ID       int64
	StartsAt time.Time    `orm:"starts_at,tz:America/Chicago"`
	EndsAt   sql.NullTime `orm:"ends_at,tz:America/Chicago"`
	LoggedAt time.Time    `orm:"logged_at"` // UTC, as without the option
}
```

The field holds the instant, and the column its date and time of day in Chicago: `22:30` in the column reads as a `time.Time` of 22:30 in Chicago, and any time you store is written as Chicago's clock showed it, whatever zone the value is in. Every write and read of the model does this in both front-ends, and so do typed predicates and assignments (`query.Col[time.Time]("starts_at").Ge(t)`), `Pluck`, `Min` and `Max`. NULL stays NULL, and the zero time is stored as `0001-01-01 00:00:00`. `gorm:"tz:America/Chicago"` means the same.

- The field is a time: `time.Time`, `sql.NullTime`, `sql.Null[time.Time]` or a pointer to one. On any other field the option is a schema error, as it is beside a codec, with a `type:` that has a zone (`timestamptz`, `datetimeoffset`), and with a name that is no zone. `Local` is refused, because it would make the stored data depend on the machine.
- The column has no zone. `AutoMigrate` creates it as `TIMESTAMP` on Postgres, where other times are `TIMESTAMPTZ`, and as the usual type elsewhere. Reading a hand-made `TIMESTAMPTZ` or `DATETIMEOFFSET` column into the field is an error naming the column: such a column stores the instant, so leave the option out.
- It takes precedence for its column over a zone set for the whole database ([`mssql.WithLocation`](connecting.md#columns-that-hold-local-time), [`postgres.WithTimestampLocation`](connecting.md#timestamp-columns), MySQL's `loc`, SQLite's `_timezone`). When every column is in one zone, that setting is the shorter way.
- A result struct of its own, such as the `R` of `query.Into` or the `T` of `query.Raw`, needs the option on its field too. An argument of a raw fragment (`Where("starts_at > ?", t)`) and the result of `PluckRaw` belong to no field, so they stay in the database's zone; use a typed predicate.
- When clocks go back, an hour repeats. Both passes are stored alike, so a time in it may read back as the other one, an hour away. A column that has to tell them apart should hold UTC.
- Zone names come from the time zone database of the system. Where there is none, as in a minimal container image, import `time/tzdata` in your program to build it in.

The index and constraint options (`unique`, `index`, `notnull`, `check`, foreign keys) are covered in depth, with composite and partial indexes, in [indexes & constraints](indexes-constraints.md).

### A string stored as bytes

`type:bytes` on a string field puts it in the backend's binary type (`BLOB`, `BYTEA`, `LONGBLOB`, or `VARBINARY(n)` with a `size:n`, which an index on MySQL and SQL Server needs), so the server compares and orders the values by their bytes, on every backend and whatever the collation of its text columns:

```go
type Card struct {
	ID       int64
	Position string `orm:"position,type:bytes"` // "Zz" sorts before "a0"
}
```

SQL Server doesn't convert a string to a binary value, so there such a field can be read but not written; give a text column a binary collation instead (`type:VARCHAR(100) COLLATE Latin1_General_BIN2`). On Postgres a string with a backslash is written as the text form of a `BYTEA` value, where `\\` stands for one backslash, so use a `[]byte` field for text that may hold one.

## Embedded structs

An anonymous embed, or a named field tagged `embedded`, flattens the inner struct's columns into the outer table rather than becoming a relation. Use `embeddedprefix:` (alias `prefix:`) to prefix the flattened columns — on an anonymous embed too, as in ``Timestamps `orm:",prefix:row_"` `` — and to disambiguate columns when you embed the same shape twice:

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

An `ID` in a struct embedded with a prefix is an ordinary column (`author_id`) of a model that has a key of its own; [tagged `pk`](conventions.md#primary-keys-and-auto-increment), it joins that key.

An anonymous embed of an unexported struct type flattens its exported fields the same way, so a shared `type base struct{ ID int64; CreatedAt time.Time }` embedded as `base` gives `id` and `created_at`. An embedded pointer to an unexported struct type (`*base`) is skipped: its fields can't be reached through a nil pointer.

An embed may be a pointer (`*Timestamps`). A nil one is stored as an empty struct, not as `NULL`: a write that includes its columns allocates the struct in the value you pass and stores the zero values of its fields, `''` or `0`, with any `autocreatetime` or `autoupdatetime` field stamped. A read allocates it too, so it is never nil afterward. Where "none" must differ from "empty", make the fields inside it pointers, which are stored as `NULL` when they are nil.

A field of the model hides one of the same name in a struct it embeds anonymously, as it does in Go, when both would be the same column or both are associations. The column, its type and its options are then those of the outer field, and nothing reads or writes the hidden one, so a model can give an embedded `ID` or `UserID` another type. Any other two fields that resolve to one column name, in any letter case — two explicit tags naming the same column, the same name in two structs embedded side by side, a field of a named embed, or an embed prefix that lands on an existing column — are a schema error naming both fields, reported before anything runs.

A named struct field *without* the `embedded` tag is an association, or a column when its tag makes it one, not an embed (see [struct fields](#struct-fields-column-or-association)). A struct field with a [codec](field-codecs.md) (`codec:json`) is one column, embedded or not. An embed tagged `-` (`orm:"-"`, `db:"-"`, `gorm:"-"`) is skipped entirely: none of its columns are mapped.

## The table name

By default the table name is the snake_case of the type name — `Post` maps to `post`, not `posts` (there is no silent pluralization). A `TableName() string` method on the type always wins:

```go
func (Post) TableName() string { return "posts" }
```

A table name is one identifier: a schema-qualified name such as `audit.events` is not supported (it is quoted as a single name), so put the tables of another schema on a connection whose default schema it is.

Postgres keeps 63 bytes of a name and cuts the rest without an error, so there `AutoMigrate` refuses a longer name of a table or a column. Give it a shorter one; for a table that exists, the first 63 bytes are the name it has.

To opt into plurals process-wide, call `orm.UseNamingStrategy(orm.NativePluralNaming)` once at startup (and `orm.RegisterPlural` for irregulars); to open a database gorm created, use `orm.UseNamingStrategy(orm.GormNaming)` instead (see [names](from-gorm.md#names-opening-a-gorm-database)). A per-type `TableName()` still takes precedence. The naming rules — and how to override each — are detailed in [conventions](conventions.md).

## Where to next

- [Conventions](conventions.md) — table naming, primary-key and foreign-key inference, and their overrides.
- [Composite keys](composite-keys.md) — tagging more than one field `pk`.
- [Indexes & constraints](indexes-constraints.md) — `unique`, `index`, `check`, and foreign keys in depth.
- [Field codecs](field-codecs.md) — transform a field on the way to and from the column.
- [CRUD with the Repo](crud.md) — reading and writing your models.
- [Associations](associations.md) — the relation fields this page skips.
