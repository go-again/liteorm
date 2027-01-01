---
name: codegen
description: Use when generating liteorm code — typed columns from a Go type, models from a live DB, typed Go from annotated SQL, the sqlc plugin, or porting gorm tags.
---

# codegen

`liteorm.org/gen` is a library (there is no `liteorm gen` command): call it from a small `go:generate` program. It emits Go from three inputs — a Go type, a live database, annotated SQL — and also ports gorm tags. There is also a sqlc process plugin. All paths are driver-free: `FromDB` takes a `liteorm.Session`, the caller wires the backend.

## Typed columns (compile-time column safety)

`FromType[T]` reflects over an existing model; `WriteColumns` emits a `<Model>Columns` variable (a struct with one `query.Column[V]` field per column, e.g. `UserColumns`) so predicates get compile-time COLUMN safety on top of the runtime-validated `query.Col`.

```go
import "liteorm.org/gen"

err := gen.WriteColumns(out /* io.Writer */, "models", gen.FromType[User]())
```

Generated usage:

```go
query.Select[User](db).Filter(UserColumns.Email.Eq("ada@x.io")).All(ctx)
```

A scalar field's `V` is its base type (pointer and `sql.Null*` unwrapped). A map, slice, array or struct field (typically a codec field) gets its Go type expression: `query.Column[map[string]any]`, `query.Column[[]string]`, `query.Column[url.URL]` (imported); a type from the model's own package is unqualified when the output package has its name. A field with no such expression (anonymous struct, instantiated generic) is left out. Columns are named after their fields; a name that repeats (two embedded `Address` fields' `City`) is prefixed with the named embedded fields' names (`HomeCity`, `WorkCity`; anonymous embeds add none), then numbered if it still repeats (`City2`).

## Models from a live DB

When a table has no Go type yet, introspect it and emit struct + TableName + columns:

```go
models, _ := gen.FromDB(ctx, sess, "users", "orders")
_ = gen.WriteModels(out, "models", models...)
```

Column types map by whole type name: any integer width → `int64` (`bigint unsigned` → `uint64`), `bit`/`boolean` → `bool` (Postgres `bit` → `string`, MySQL `bit(n>1)` → `[]byte`), floats → `float64`, `numeric`/`decimal` → `string` (exact; re-type the field for a decimal type), binary → `[]byte`, date/time → `time.Time` (`time` on MySQL and SQLite and `timetz` → `string`; MySQL `year` → `int64`; SQL Server `rowversion`, `image`, `hierarchyid`, `geometry`, `geography` → `[]byte`), everything else (text, `uuid`, `json`, `interval`, ranges, arrays) → `string`. On Postgres that string is the server's text form (`{a,b}`, `[1,10)`, `1 day`), read and written. Re-type geometric and `tsvector` columns (`pgtype.Point`, `pgtype.TSVector`), which do not scan into a string. Names: any non-letter/digit separates words (`first-name` → `FirstName`), letters keep their script (`éclat` → `Éclat`), a name not starting with an upper-case letter gets `Col` (`2fa` → `Col2fa`). Two columns mapping to one Go name (`user_id`, `user.id`) give `UserID` and `UserID2`, each keeping its own `db:` tag; tables likewise; a `table_name` column becomes `TableName2` (the struct has a `TableName()` method). Nullable columns become pointers (`*string`, `*time.Time`; `[]byte` stays), the typed column keeps the base type; primary-key columns get `db:"col,pk"` (composite too) and are never pointers. Other `NOT NULL` columns get `notnull`. A sole integer key reads as auto-increment, and gets `noauto` when the database doesn't number it (no identity, sequence, `AUTO_INCREMENT` or computed default); remove that if a trigger does. Columns the database computes (`GENERATED ALWAYS AS`, SQL Server computed and `rowversion`) get `orm:"col,readonly"`.

The tags also hold the table's column types and indexes, so `orm.Diff[Model]` against the source table lists at most the indexes that the struct's comment names, and `AutoMigrate` recreates both on an empty database of the same kind:

- `type:` appears only where the plain Go type would give another column there (`orm:"qty,type:int"`; a `BIGINT` gets none). It ties the model to THAT database (`datetime`, `tinyint(1)`, `nvarchar(50)`): remove the types from your copy before using it on another one. It also decides how values are bound (SQL Server's time and `varchar` types, MySQL's `bigint unsigned`, `bit(n)`, `float`, `json`, SQLite's `date`), so keep it on the database it came from.
- Indexes become `index:name` / `uniqueindex:name`, composite ones with the position where the fields are in another order (`:2`), `:desc`, `:length=20`, and on Postgres `:nullslast`/`:nullsfirst` where a model's index would place NULLs elsewhere. A type with a comma or an index with a predicate comes in a `gorm` tag beside the `db` tag (`db:"total" gorm:"type:decimal(10,2);index:ix_total,where:total > 0"`); liteorm reads both.
- What no tag can say gets no tag, and a line in the struct's comment (`The tags can't say: - index ix_slug: …`): expression, GIN, full-text, clustered, `INCLUDE`, collation and operator-class indexes; on SQL Server also unique ones on nullable columns. Create those in a migration, or add the tag yourself.
- A default that is a plain number, boolean or text is in the tag (`orm:"stock,default:1"`; `default:0.00;omitzero:false` in a `gorm` tag). It is for the DDL only: `Create` still stores a zero value as it is; add `omitzero` to your copy to get the default instead. Every other default (expression, time, binary, text with a comma, backslash or line break) is in the struct's comment (`The tags leave out the defaults of these columns: - added: now()`); add `default:(now())` to your copy where a new database needs it. Not carried over: checks, foreign keys, collations.

`FromType` + `WriteColumns` is "struct is the source of truth, emit columns"; `FromDB` + `WriteModels` is "DB is the source of truth, emit the struct too."

## SQL → typed Go (annotated queries)

Parse sqlc-style `-- name: X :cmd` files into typed functions over the liteorm runtime. Result/arg Go types come from companion directives (this path does not parse SQL):

```sql
-- name: GetUser :one
-- liteorm:result User
-- liteorm:arg id int64
SELECT id, name FROM users WHERE id = ?;
```

```go
qs, _ := gen.ParseQueries(string(src)) // src []byte is the .sql file's contents; it takes a string
// MySQL SQL ('it\'s ?', # comments, /*! … */): gen.ParseQueries(string(src), gen.WithDialectFeatures(db.Dialect().Features())) or the dialect.Feat* flags
_ = gen.WriteQueries(out, "main", qs)  // emits GetUser(ctx, sess, id) (User, error)
```

Commands: `:one` (T, error; ErrNoRows when empty), `:many` ([]T, error), `:exec` (error), `:execrows` (int64 affected), `:execresult` (liteorm.Result), `:execlastid` (int64). `:one`/`:many` always need a `-- liteorm:result <Type>` directive; a scalar result type (`-- liteorm:result int64`, `string`, …) is scanned directly instead of as a struct. Args default to `any` and `argN` when undeclared; their count is the highest `$N`, or else the number of `?`, outside strings, quoted identifiers and comments (with `$N`, `?` is the jsonb operator). Query names must be Go identifiers and not an imported package's name (`query`, `context`); two queries declaring one name (`GetUser` twice, `GetUser` + `getUser` share `getUserSQL`) are an error before anything is written. Arg names are made unique per function: a repeat or a clash with `ctx`, `sess`, a local (`rows`, `err`, …) or an imported package (`query`, `time`, …) gets a numeric suffix (`id2`), a Go keyword a trailing `_`. SQL with backticks (MySQL identifiers) is emitted as an interpreted string literal.

Wire it with `go generate`:

```go
//go:generate go run ./generate
```

## sqlc-gen-liteorm (sqlc process plugin)

For teams already on sqlc: sqlc parses schema + queries and invokes `sqlc-gen-liteorm` as a process plugin, which emits the same liteorm-runtime typed functions. Install it with `go install liteorm.org/cmd/sqlc-gen-liteorm@latest` (the binary must be on `PATH`), then configure `sqlc.yaml`:

```yaml
version: "2"
plugins:
  - name: liteorm
    process:
      cmd: sqlc-gen-liteorm
sql:
  - schema: schema.sql
    queries: query.sql
    engine: postgresql
    codegen:
      - plugin: liteorm
        out: db
        options: { package: db }
```

Options: `package` (default `db`) and `filename` (default `query.liteorm.go`); malformed options, an unknown key or a wrongly typed value fail generation.

This path does parse SQL (sqlc does it), so result/arg types are inferred — no `liteorm:` directives needed. Types keep the catalog's width (`integer` → `int32`, `real` → `float32`, `float(53)` → `float64`; `varchar(255)` is `string` like `varchar`), nullable columns are pointers, `numeric`/`decimal` are `string`, `json` is `[]byte`, unknown types are `any`. A command with no liteorm form (`:batchexec`, `:copyfrom`) is an error. Parameter names are de-duplicated the same way (`id`, `id2`), and row-struct fields too when distinct columns map to one Go name (`UserID`, `UserID2`). Rows scan by column name, so a query returning two columns of the same name fails generation, naming the query and column: alias them (`a.id AS a_id, b.id AS b_id`).

## Gorm tag porter (PortSource / PortPackage)

Rewrite `gorm:"..."` struct tags into native `orm:"..."` tags (and `gorm.DeletedAt` → `*time.Time` + `softdelete`) on Go source, so a gorm codebase can drop the gorm dependency. It edits only tag literals and that one field type; everything else stays byte-for-byte.

```go
out, notes, err := gen.PortSource(src /* []byte of Go source */)
// out = rewritten source; notes = []gen.Note{Pos, Message} (dropped keys, import hints)
outs, notes, err := gen.PortPackage(map[string][]byte{"base.go": b, "user.go": u}) // one package's files together
```

The porter sees only the source it is given: port a package's model files together with `PortPackage` so a base struct in its own file is resolved. Types it can't see (other packages) are reported in notes, not guessed.

Output keeps gorm's names, because the ported model (no gorm tags left) is named with liteorm's default naming:

- rewritten tags start with gorm's column: `TLSMode` + `gorm:"not null"` → `orm:"tls_mode,notnull"`;
- untagged column fields of a model gain `orm:"<gorm column>"` when it differs from the default: `APIKey` → `orm:"api_key"`;
- a struct field is a column or a relation as `orm` reads its original tags: `column:` or a column-only option (`type:`, `not null`, `index`, …) makes it a column unless a relation option (`foreignKey`, `many2many`, …) is beside it (`Settings Settings` + `gorm:"type:json"` → `orm:"settings,type:json"`); untagged, a local struct (pointer, slice) is a relation unless the source gives it a `Scan`/`Value` method, a slice of Scanners a column;
- relation fields gain `fk:`/`references:`/`joinfk:`/`joinref:` when liteorm would infer other columns than gorm: `ALBSnippet ALBSnippet` → `orm:"fk:alb_snippet_id"`; a has-one whose key liteorm would find on the owner keeps (or gets) a gorm tag, with a note; a relation in a base struct that gorm joins differently in each embedding model gets only a note;
- models gain `func (T) TableName() string` returning gorm's plural table (`ALBSnippet` → `"alb_snippets"`), unless they declare one or inherit one through an anonymous embed at any depth (gorm used the promoted one; a note says so).

A model is a top-level struct with a gorm tag, a `gorm.Model` embed, a `gorm.DeletedAt` or `ID` field (the gorm types also through a local alias), an anonymous embed of a struct that has one (`struct{ Base; APIKey string }`), or one referenced by a relation field of another model in the ported source (a struct stored in a column, by its tags or its own `Scan`/`Value` method, is not). So a DTO with an `ID` field in the ported files gains `TableName()` and key/timestamp tags too: review the output and remove them, or don't port that struct. Only an anonymous embed blocks `TableName()` (the method would be promoted into every embedder): such a struct gets gorm column names, and a `TableName()` only if it is a relation target and every embedder has its own; otherwise, if it is model-like or a relation target, a note with gorm's table. A struct flattened by a named `gorm:"embedded"` field still gets `TableName()` when it is a table. A `serializer:` target struct is not a model: no `TableName()`, untagged fields keep their names, gorm tags still rewritten. Untagged fields, and anonymous embeds (standard-library types aside), of types not in the ported source are reported in notes rather than handled. A `TableName()` added to any struct is inherited by structs embedding it outside the ported source: give those their own. A type declared in two files (build-tagged variants) is ported by its later declaration only and reported: port each variant on its own.

Each tag keeps its gorm meaning, the one the orm package gives the original gorm tag: `<-:false`/`->` → `readonly`, `->:false` with `<-` → `writeonly`, `->:false` alone → `readonly,writeonly`, `-` and `-:all` → `-`, `-:migration` → `nomigrate`, LiteORM's own `softdelete` / `nomigrate` keys in a gorm tag → the same flags, any other ignore value (`-:` included) dropped with a note, the field left as it is, `\;` → a literal `;`. A field keeps its gorm tag, with a note, when its only unportable index option is `where:` or the `composite:` of an unnamed index, a value contains a comma (`type:decimal(10,2)`, `default:'a,b'`), since orm tag options are comma-separated, or it is written on create only or update only (`<-:create`, `<-:update`), which the orm tag has no form for; the orm package reads it natively. `autoCreateTime`/`autoUpdateTime` on an integer field port with their unit (`autocreatetime`, `autocreatetime:milli`, `autocreatetime:nano`: Unix seconds, ms or ns, as gorm stamps them); on a time field a unit is dropped with a note, since gorm ignores it there and orm rejects it. Index entries take the native form (`index:n,priority:2` → `index:n:2`, with `sort:desc` → `index:n:2:desc`, `length:9` → a last `:length=9`, `uniqueIndex:n` → `uniqueindex:n`, unnamed `uniqueIndex` → `unique`; on a soft-delete model a last `:includedeleted`, as in `uniqueindex::includedeleted`, since gorm's index covers deleted rows); `default:v` → `default:v,omitzero` (a zero value stores the default, as in gorm), and a model's single integer key, an untagged `ID` included, gains `omitzero` (a set key is written, as in gorm); other index options (`type:`, `expression:`, a `class:` other than `UNIQUE`) are dropped with a note, since the orm package rejects them in either tag — declare such an index in a migration.

After porting, run `goimports -w` (the port leaves gorm.io/gorm unused and needs database/sql). Porting is about cleanliness and dropping the dependency: the ported model behaves as gorm treats the original, apart from what the notes report.

## Pitfalls

- `WriteColumns`/`WriteModels`/`WriteQueries` gofmt their output and error if it won't parse or would declare a name twice — fix the input types, not the generated file (it's `DO NOT EDIT`).
- In the annotated-SQL path, a `:one`/`:many` query without a `-- liteorm:result` directive is an error, scalar or not.
- Emitted result/arg type strings are verbatim — they must be valid in the generated package (a local type, a builtin, or `time.Time`, which is imported when used).

## Deeper

- Guide: [../../docs/guides/query.md](../../docs/guides/query.md)
- API: https://pkg.go.dev/liteorm.org/gen
