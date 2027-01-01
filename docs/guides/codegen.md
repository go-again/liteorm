# Code generation

LiteORM's runtime is fully usable without generating anything: `query.Col[V]("name")` builds typed predicate tokens, and the orm front-end reflects over your structs. Code generation buys you *compile-time* safety on top of that runtime — a typed column variable the compiler checks, model structs lifted from a live database, and typed Go functions for hand-written SQL. The generator is in `liteorm.org/gen`; a sqlc plugin and a gorm-tag porter round out the toolkit.

Pick the mode that fits where your source of truth lives:

- Your Go structs are canonical, and you want compile-time-safe columns → [typed columns](#typed-columns-from-a-go-type).
- The database is canonical, and you have no Go types yet → [models from a live database](#models-from-a-live-database).
- You write SQL by hand and want typed Go wrappers → [SQL to typed Go](#sql-to-typed-go) or [the sqlc plugin](#the-sqlc-plugin).
- You are porting a gorm codebase → [the gorm porter](#the-gorm-porter).

The `gen` package is driver-free: the DB-introspecting paths take a `liteorm.Session`, so you wire the backend.

## Typed columns from a Go type

`gen.FromType[T]` reflects over an existing model; `gen.WriteColumns` emits a typed column struct for it. The struct stays the source of truth — the generator only mirrors its columns.

```go
import "liteorm.org/gen"

f, _ := os.Create("usercols.gen.go")
defer f.Close()
gen.WriteColumns(f, "models", gen.FromType[User]())
```

The output is a struct of `query.Column[V]` values:

```go
var UserColumns = struct {
	ID    query.Column[int64]
	Name  query.Column[string]
	Email query.Column[string]
}{
	ID:    query.Col[int64]("id"),
	Name:  query.Col[string]("name"),
	Email: query.Col[string]("email"),
}
```

You then build queries against typed columns — a typo or a wrong-typed comparison is a compile error rather than a runtime surprise:

```go
users, err := query.Select[User](db).Filter(UserColumns.Name.Eq("alice")).All(ctx)
```

A scalar field's `V` is its base type: a pointer or `sql.Null*` field maps to the type it wraps. A field of any other type — a map, slice, array or struct, typically a [codec](field-codecs.md) field — gets its Go type expression: `query.Column[map[string]any]`, `query.Column[[]string]`, `query.Column[Address]`, usable in `Eq` and as an assignment in `Set` like any column. A type from another package is qualified by its package name and imported (`query.Column[url.URL]`); a type from the model's own package is left unqualified when you write into a package of that name, the usual `//go:generate` setup next to the model. A field whose type has no such expression (an anonymous struct, an instantiated generic type) is left out.

Each column is named after its field. When a field name occurs more than once — the `City` of two embedded `Address` fields, ``Home Address `orm:",embedded,embeddedprefix:home_"` `` and `Work` — those columns are prefixed with the names of the named embedded fields they come through (`HomeCity`, `WorkCity`); an anonymous embed adds no prefix, as Go promotes its fields. A name that still repeats gets a numeric suffix (`City2`). `WriteColumns` and `WriteModels` return an error, writing nothing, rather than emit a file that would not compile: a field name that is not an exported Go identifier or repeats within its model, or two models of one name.

## Models from a live database

When the database already exists and you have no Go types for some tables, `gen.FromDB` introspects them and `gen.WriteModels` emits the struct *plus* its `TableName` method *plus* the typed columns. Each SQL column type is mapped to a Go type by its whole type name with any length or precision dropped: integer types of every width (`int`, `bigint`, `tinyint(1)`, `int unsigned`, …) become `int64`, `bit` and `boolean` become `bool`, floating types become `float64`, binary types become `[]byte`, and date and time types become `time.Time`. The same name maps to the same type on every database, except where the values wouldn't fit: `bigint unsigned` becomes `uint64`; `bit` with more than one bit on MySQL and MariaDB becomes `[]byte`; `bit` on Postgres, a string of zeros and ones, becomes `string`; and `time` on MySQL, MariaDB and SQLite, where it can be negative or longer than a day or is plain text, becomes `string`, as `time with time zone` does on Postgres; `year` on MySQL and MariaDB becomes `int64`, since the server takes the text `0` for the year 2000; and `rowversion`, `image`, `hierarchyid`, `geometry` and `geography` on SQL Server become `[]byte`. The exact decimals `numeric` and `decimal` become `string`, which keeps every digit where a `float64` would round. Everything else — character types, `uuid`, `json`, `interval`, ranges, geometric types, arrays — becomes `string`. On Postgres such a field reads and writes an array, range, `interval`, `inet` or `cidr` column as [the text the server prints](postgres.md#arrays-ranges-intervals-and-network-addresses), `{a,b}` or `[1,10)`; a geometric or `tsvector` column does not scan into a string, so re-type its field with the matching `pgtype` type (`pgtype.Point`, `pgtype.TSVector`). Re-type a generated field when you want a narrower or richer Go type, such as a decimal type. `gen.GoType` exposes the mapping, under `gen.CoarseTypes` for this one and `gen.PreciseTypes` for the sqlc plugin's. Field and struct names come from the column and table names (`user_id` → `UserID`): every character that is not a letter or digit separates words (`first-name` → `FirstName`), letters keep their script (`éclat` → `Éclat`), and a name that doesn't start with an upper-case letter gets the prefix `Col` (`2fa` → `Col2fa`), so any name gives a valid exported identifier. The one kind of column `WriteModels` can't map is one a struct tag can't name, with a comma, a backtick or surrounding spaces in its name or named `-`: it returns an error naming the column, and the table needs a hand-written model or a renamed column. When two columns of a table map to one name (`user_id` and `user.id`), the second gets a numeric suffix (`UserID2`) and each field keeps its own column tag, and two tables mapping to one name are told apart the same way. A column that would be named `TableName`, the method the struct gets, is `TableName2` by the same rule.

The struct keeps what the database says about each column. A nullable column's field is a pointer (`*string`, `*time.Time`), so a NULL scans into it; a `[]byte` holds NULL as `nil` and stays as it is, and the typed column is `query.Column[string]` either way. Each primary-key column is tagged `pk` (`db:"code,pk"`), composite keys included, and a key column is never a pointer. Every other `NOT NULL` column is tagged `notnull`. As for any model, an integer key that is the table's only one is read as auto-increment. When the database doesn't number it, by an identity, a sequence, `AUTO_INCREMENT` or a default that isn't constant, the key is tagged `noauto`, so `Create` writes the one you set. Take the `noauto` out of your copy if a trigger fills the key. A column that the database computes from others (`GENERATED ALWAYS AS`, a computed column on SQL Server), or a `ROWVERSION`, is tagged `readonly` (`orm:"full_name,readonly"`), so writes leave it out and an insert [reads it back](declaring-models.md#columns-the-database-computes). A dialect that doesn't report nullability and keys (none of the bundled ones) gets plain fields with no `pk` tags.

```go
models, err := gen.FromDB(ctx, sess, "users", "orders")
if err != nil {
	return err
}
gen.WriteModels(f, "models", models...)
```

Use `WriteModels` for DB-introspected models (no Go type yet) and `WriteColumns` for models whose struct you already maintain.

### Column types and indexes

The tags also say what the plain Go types don't: the types of the columns and the indexes of the table. On the database it was read from, `orm.Diff` of the model is then empty but for what the comment of the struct names (see below), and `AutoMigrate` on an empty database of that kind makes columns of the same types and the same indexes.

```go
// Order maps table "orders".
type Order struct {
	ID       int64      `orm:"id,pk,type:int"`
	Code     string     `orm:"code,type:varchar(20),notnull,uniqueindex:ux_orders_code"`
	Customer int64      `orm:"customer,notnull,index:ix_orders_customer_placed"`
	Placed   *time.Time `orm:"placed,type:datetime,index:ix_orders_customer_placed:desc"`
	Total    string     `db:"total" gorm:"type:decimal(10,2);not null;index:ix_orders_total,where:([total]>(0))"`
}
```

- **A `type:` ties the model to the database it was read from.** `datetime` is a type of SQL Server and MySQL, and Postgres has none of that name. To use one model on several databases, take the types out of your copy.
- A field gets a `type:` only where LiteORM would make another column for its Go type: an `INT` of MySQL gets `type:int`, as an `int64` field is a `BIGINT`, and a `BIGINT` gets none.
- The type also decides how values are bound, so that a filter finds the value you read: in the [declared types of SQL Server](../reference/dialects.md#declared-types-on-sql-server), and in the `BIGINT UNSIGNED`, `BIT(n)`, `FLOAT` and `JSON` [columns of MySQL](../reference/dialects.md#column-types) and the `DATE` of SQLite.
- An index keeps its name, the order of its columns, `desc`, the prefix lengths of MySQL, and its predicate. On Postgres a column has [`nullslast` or `nullsfirst`](indexes-constraints.md#choosing-the-place-of-nulls) where the index of a model would put its `NULL`s elsewhere, which makes the model one for Postgres alone. The index behind a `UNIQUE` constraint is a unique index of the model. On SQLite such an index has no name of its own, so the model gives it one.
- An `orm` tag can't hold a comma in a value, nor a predicate. A field that needs one has a `gorm` tag beside its `db` tag; LiteORM [reads both](declaring-models.md#the-tag-grammar).

Where no tag describes an index or a type, the model has none for it, and the comment of the struct names it with the reason:

```go
// Article maps table "articles". The tags can't say:
//   - index ix_articles_slug: it has an expression in its key: (lower(slug))
//   - index ix_articles_tags: it is of another kind than a tag declares: gin access method
type Article struct {
```

Such an index is one over an expression, one of another kind (`GIN`, full-text, clustered), or one with a collation, an operator class or `INCLUDE`. `Diff` lists it among the removed indexes, which [`AutoMigrate` never drops](migrations.md#additive-sync-with-automigrate), and a new database needs a [migration](migrations.md) that creates it. One ordinary kind of index belongs here too: on SQL Server, a unique index on a column that can hold a `NULL` takes only one row with a `NULL`, where that of a model [takes many](indexes-constraints.md#nulls-in-a-unique-index). To have such an index in new databases, add its tag to your copy; `Diff` of the old database then lists it as changed, and nothing happens to it there.

A default that is a plain number, a boolean or a text is in the tag, so that a new database gets it too. The comment names any other one, as the database writes it:

```go
// Product maps table "products". The tags leave out the defaults of these columns:
//   - sku: gen_random_uuid()
//   - added: now()
type Product struct {
	ID    int64      `db:"id,pk"`
	SKU   string     `orm:"sku,type:uuid,notnull"`
	State string     `orm:"state,notnull,default:draft"`
	Stock *int64     `orm:"stock,default:1"`
	Price string     `db:"price" gorm:"type:numeric(10,2);not null;default:0.00;omitzero:false"`
	Added *time.Time `db:"added"`
}
```

- The comment has expressions, times and dates, binary values, and a text with a comma, a backslash or a line break. Where a new database needs such a default, add it to your copy: `default:(gen_random_uuid())`.
- The default in the tag is for the table alone. `Create` stores a `Stock` of 0 as 0, and a nil one as NULL, as without the tag. To have the default for a field that isn't set, [add `omitzero`](declaring-models.md#zero-values-and-defaults) to your copy. In a `gorm` tag that is the rule without it, so there the model has `omitzero:false`.
- `Diff` doesn't compare defaults, and `AutoMigrate` leaves those of an existing column alone.

The model doesn't say what else the table has: checks, foreign keys, collations, comments and the name of the primary key. Add to your copy what a new database needs.

## SQL to typed Go

The `gen` package also turns annotated `.sql` files into typed Go functions over the LiteORM runtime. It uses the sqlc annotation grammar — `-- name: Name :cmd` — so existing sqlc query files parse unchanged. The command verb selects the function shape:

| Command | Returns |
| --- | --- |
| `:one` | `(T, error)` — `ErrNoRows` when empty |
| `:many` | `([]T, error)` |
| `:exec` | `error` |
| `:execrows` | `(int64, error)` — rows affected |
| `:execresult` | `(liteorm.Result, error)` |
| `:execlastid` | `(int64, error)` — last insert id |

This mode does not parse the SQL itself, so the result type and argument types are supplied by lightweight LiteORM directives — `-- liteorm:result <Type>` and `-- liteorm:arg <name> <type>`:

```sql
-- name: GetUser :one
-- liteorm:result User
-- liteorm:arg id int64
SELECT id, name, email FROM users WHERE id = ?;

-- name: ListActive :many
-- liteorm:result User
SELECT id, name, email FROM users WHERE active = ?;
```

Result and arg types are emitted verbatim, so they must be valid in the generated package — a local type like `User`, a builtin like `int64`, or `time.Time`, which the generated file imports when a query uses it. The `:exec` family needs no result directive. When you omit `-- liteorm:arg`, the argument count is inferred from the placeholders — the highest `$N`, or else the number of `?` — ignoring any inside strings, quoted identifiers and comments; with `$N` placeholders a `?` is the Postgres jsonb operator, not a parameter. The text is read as LiteORM reads the `?` markers of a fragment. By default a backslash escapes a quote only in a Postgres `E'…'` string, `--` and `/* … */` are the comments, and block comments don't nest. `gen.WithDialectFeatures(f)` reads it as the backend with features `f` does; pass `db.Dialect().Features()` of an opened session, or the flags themselves. Under `dialect.FeatBackslashEscapes` a backslash escapes the next character in every `'…'` and `"…"` string, as MySQL and MariaDB read them, so the `?` in `'it\'s ?'` is no parameter. Under `FeatHashComment`, `#` starts a comment. Under `FeatExecutableComment` and `FeatMariaDBExecutableComment`, the markers in a `/*! … */` or `/*M! … */` comment count, since the server runs it. Under `FeatNestedComment`, block comments nest. The SQL alone can't tell these readings apart, so a MySQL query file that escapes with backslashes or comments with `#` needs the option. Argument names are made unique in each generated function: a repeated name, or one that would clash with the function's own identifiers (`ctx`, `sess`, its locals such as `rows` and `err`, or an imported package such as `query`), gets a numeric suffix (`id`, `id2`), and a Go keyword gets a trailing underscore (`type_`). SQL containing backticks, such as MySQL quoted identifiers, is emitted as an interpreted string literal, so it generates like any other query.

Each query declares a function named after it and a constant holding its SQL, named with the first letter lowered and `SQL` appended (`getUserSQL` for `GetUser`). A query name that isn't a Go identifier (`select`, `1abc`) or is the name of a package the file imports (`query`, `context`) is an error, and so are two queries that would declare one name: a name given twice, `GetUser` beside `getUser` (one constant), or `getUserSQL` beside `GetUser`. `WriteQueries` reports both queries and writes nothing.

Generate from a Go program:

```go
src, _ := os.ReadFile("queries.sql")
queries, err := gen.ParseQueries(string(src))
if err != nil {
	return err
}
gen.WriteQueries(f, "db", queries)
```

A `:one` returning a struct is backed by `query.Raw`; a scalar `:one` (`int64`, `string`, …) is read with a plain `Scan`. See `examples/queries` for the full `go generate` loop.

## The sqlc plugin

If you already run sqlc, the standalone process plugin `liteorm.org/cmd/sqlc-gen-liteorm` emits the same LiteORM-runtime functions with **full type inference and no annotations**. sqlc parses your schema and queries, infers each query's result columns and parameter types from the catalog, and hands the typed result to the plugin — so multi-column reads get a generated row struct and every argument is typed for you. Because the catalog states each column's exact type, the plugin keeps its width (`smallint` → `int16`, `integer` → `int32`, `real` → `float32`, `float(53)` → `float64`; any other length or precision, as in `varchar(255)`, leaves the type as it is), makes a nullable column a pointer, reads `json` as `[]byte`, and types a column whose type it doesn't know as `any`; `numeric` and `decimal` are `string` here too. sqlc commands with no LiteORM form (`:batchexec`, `:copyfrom`, …) fail generation with an error naming the query. Parameter names are made unique the same way as in the annotation path (`id`, `id2`), and so are row-struct field names when two distinct columns map to one Go name (`user_id` and `"User_ID"` give `UserID`, `UserID2`). Rows are read into the struct by column name, so a query returning two columns with the same name fails generation with an error naming the query and the column: alias them in the SQL (`SELECT a.id AS a_id, b.id AS b_id`).

Install the plugin binary with `go install liteorm.org/cmd/sqlc-gen-liteorm@latest` (it lands in `$(go env GOPATH)/bin`, which must be on `PATH`), then wire it in `sqlc.yaml`:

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

The options are `package`, the generated file's package (default `db`), and `filename`, its name (default `query.liteorm.go`). Malformed options, an unknown key or a value of the wrong type fail generation with an error naming the problem.

This complements the annotation-based generator: the plugin is zero-annotation but requires a sqlc-parseable schema; `gen.ParseQueries` needs the type directives but parses any SQL.

## The gorm porter

`gen.PortSource` (one file) and `gen.PortPackage` (the files of one package, ported together) are source-to-source rewriters, not a runtime emulator. They parse Go source, rewrite `gorm:"..."` struct tags into LiteORM's native `orm:"..."` tags, and rewrite the `gorm.DeletedAt` field type to `*time.Time` (tagged `softdelete`), whose JSON is `null` or the time, as before — so a gorm codebase can drop the `gorm.io/gorm` dependency and keep idiomatic, LiteORM-native models. Only tag literals and the `DeletedAt` type are touched, and `TableName()` methods are added; all other formatting is preserved.

The output keeps gorm's names. A ported model has no gorm tags left (apart from a field that keeps its gorm tag, below), so LiteORM names it with its default naming, which differs from gorm's for runs of capitals (`TLSMode` is `tlsmode` natively, `tls_mode` in gorm) and for table names (singular natively, gorm's plurals in gorm). The porter writes gorm's name out wherever the two differ:

- every rewritten tag of a column starts with gorm's column name: ``TLSMode string `gorm:"not null"` `` → `orm:"tls_mode,notnull"`; the tag of an embedded or relation field has no column name, since every token of it is an option (``Home Address `gorm:"embedded;embeddedPrefix:home_"` `` → `orm:"embedded,embeddedprefix:home_"`, ``Company Company `gorm:"foreignKey:CompanyID"` `` → `orm:"fk:CompanyID"`);
- a field that carries an `orm` tag beside its `gorm` tag keeps one `orm` key: the gorm options are merged into it, and the existing `orm` tag wins a conflict — its column name, any option it sets (`noauto` and `autoincrement` count as one), and a `-` on either side, which keeps the `orm` tag as it is: `` `gorm:"size:64;not null" orm:"name,size:32"` `` → `orm:"name,notnull,size:32"`;
- an untagged column field of a model gains one: `APIKey string` → `orm:"api_key"` (fields named the same either way stay untagged);
- a struct field is a column or a relation as the `orm` package reads its original tags: a gorm tag that names a column (`column:`) or has an option only a column takes (`type:`, `not null`, `index` …) makes it a column, unless a relation option (`foreignKey`, `many2many`, `polymorphic` …) is beside it (``Settings Settings `gorm:"type:json"` `` → `orm:"settings,type:json"`); without either, a struct declared in the ported source, a pointer to one or a slice of them is a relation unless the source gives it a `Scan` or `Value` method, and a slice of `Scanner`s is a column;
- a relation field gains the options it takes to join on the columns gorm joins on, when LiteORM would infer others: `ALBSnippet ALBSnippet` → `orm:"fk:alb_snippet_id"`, a many-to-many to a `Country` keyed by `Code` → `joinref:country_code`. A has-one whose key LiteORM would find on the owner keeps its `gorm` tag, or gets one, and a note says why. A relation in a struct embedded in several models has one tag for all of them: when gorm joins it on other columns in each, a note asks you to declare it in those models. A polymorphic relation keeps its options, and the owner's column that gorm names in `foreignKey` becomes `references`. An embedded field and a field stored through a serializer are not relations and gain none;
- a model's single integer key gains `omitzero`, also when it is a key only by its name, `ID`: gorm writes a key that is set, and an `orm` tag needs the option for that ([setting the key of a new row](conventions.md#setting-the-key-of-a-new-row)). A key with `autoIncrement:false` or `omitzero:false` does not;
- an `id` field that gorm leaves out of the key, because another field is a key through a gorm `primaryKey`, gains `pk:false`, since beside an `orm`-tagged key it would otherwise join a composite one: `ID int64` next to ``Code string `gorm:"primaryKey"` `` → `orm:"id,pk:false"`. Such an `id` field in a struct the model embeds can't be tagged in place, so the notes report it;
- a model gains a `TableName()` returning gorm's table, unless it already declares one or inherits one: `func (ALBSnippet) TableName() string { return "alb_snippets" }`.

The porter only sees the source you give it. Port a package's model files together with `gen.PortPackage`, so a base struct in its own file is resolved. A type it can't see (another package, or a file left out) is reported in the notes rather than guessed at. A type declared in two of the files (build-tagged variants) is ported by its later declaration only and reported, so port each variant on its own.

A struct counts as a model when it carries a gorm tag, embeds `gorm.Model`, has a `gorm.DeletedAt` or `ID` field, anonymously embeds a struct that does (`type APIUser struct{ Base; APIKey string }` with the `ID` in `Base`), or is the type of a relation field of another model in the ported source. A struct stored in a column, through its tags or its own `Scan` or `Value` method, is not a model for being a field's type.

The porter can't tell a table from a struct that only looks like one, so review its output. A plain API struct with an `ID` field in the files you port, such as a response type, counts as a model too: it gains a `TableName()`, the key's `omitzero` and the options of its timestamps. They do nothing as long as no `Repo` uses the struct, but they mislead a reader. Remove them, or leave such structs out of the source you port.

Only an anonymous embed promotes methods, and that shapes where `TableName()` goes:

- A struct that inherits a `TableName()` through an anonymous embed, at any depth, keeps it. As in Go, the shallowest depth decides, and two methods at that depth promote neither, so the struct gets gorm's default table name written out. gorm used the promoted method (`type UserWithRole struct{ User; Role string }` reads `User`'s table), so the porter adds none and notes where the name comes from.
- A `TableName()` the porter adds to any struct is inherited by a struct that embeds it outside the ported source; the note says so, and each such struct needs its own `TableName()`.
- A struct with neither an `ID` nor a gorm tag (`type Membership struct{ UserID uint; Role string }`) isn't taken for a model, though gorm migrates it when it is passed one. When it holds the key of a model in the ported source, a note gives the name gorm has for its table; add the `TableName()` if it has one.
- A struct embedded anonymously gets a `TableName()` only when it is a table (a relation target) and every struct embedding it declares or gets its own, which shadows the promoted one. Otherwise it gets none, since it would rename the structs embedding it; if it looks like a model or is a relation target, the notes say so and give gorm's table name.
- An embed through a type alias (`type Alias = Base`) counts as an embed of the aliased type, as in Go.
- Its untagged fields still gain gorm's column names either way. A struct flattened through a named `embedded` field (``Home Address `gorm:"embedded"` ``) passes on no methods, so it still gets a `TableName()` when it is also a table (`Order.Address`). A struct stored in a single column through a `serializer:` tag is not a model: it gets no `TableName()` and its untagged fields keep their names, but its gorm tags are rewritten like any other. An untagged field whose type is declared outside the ported source can't be classified as a column or a relation, so it is reported in the notes with the gorm column name to use, rather than tagged. An anonymous embed of such a type is reported too, unless it comes from the standard library (`sync.Mutex`): it may make the embedding struct a model, or give it a `TableName()`.

```go
out, notes, err := gen.PortSource(src)
if err != nil {
	return err
}
os.Stdout.Write(out)
for _, n := range notes {
	fmt.Printf("%s  %s\n", n.Pos, n.Message) // line:col, message
}

// Several files of one package: map file name -> source, in and out.
outs, notes, err := gen.PortPackage(map[string][]byte{"base.go": base, "user.go": user})
// notes' Pos is "file:line:col"
```

The returned notes flag things you should handle by hand — an embedded `gorm.Model`, also through a local alias such as `type M = gorm.Model` (reported with a base struct to declare once and embed in its place, which keeps the field names, the columns and `ID uint`), a `gorm.DeletedAt` alias field (rewritten like the type itself; the alias declaration is left for you to remove), dropped unsupported tag keys, unclassified fields and embeds, each added `TableName()` and each one left out on purpose, a type declared in two of the ported files, a `CreatedAt` or `UpdatedAt` of a type that may or may not be a time, the text columns of each model without a size (gorm doesn't limit them, but on MySQL and SQL Server they are [255 characters](from-gorm.md#whats-different-and-why) here: add `size:max` where that is too short), and a reminder to run `goimports`, since the port leaves `gorm.io/gorm` unused and needs `database/sql`. Index entries take the native form: `index:idx_prio,priority:2` becomes `index:idx_prio:2`, `index:idx_prio,priority:2,sort:desc` becomes `index:idx_prio:2:desc`, `uniqueIndex:idx_a_b` becomes `uniqueindex:idx_a_b`, a `length:255` ends the entry as `:length=255`, and an unnamed `uniqueIndex` becomes `unique`. On a model with a soft-delete column, its own or an embedded one, each unique index gets [`includedeleted`](soft-delete.md#keeping-the-value-of-a-deleted-row-taken) (`uniqueindex:idx_a_b:includedeleted`, `uniqueindex::includedeleted`), since gorm's covers the deleted rows; one whose `where:` predicate names the soft-delete column is left at that, and a field that keeps its gorm tag gets `includeDeleted` there. Index options the `orm` package doesn't support (`type:`, `expression:`, a `class:` other than `UNIQUE`) are dropped with a note, since the `orm` package rejects them in either tag; declare such an index in a migration. A `default:` ports with [`omitzero`](declaring-models.md#zero-values-and-defaults), since gorm stores the default for a zero value. A flag ports with the meaning gorm gives its value: a bare key or any value but an empty one and `false` sets it (`autoCreateTime:0` → `autocreatetime`, `notNull:off` → `notnull`), and an empty or `false` value leaves it off; `index:` and `uniqueIndex:` entries are dropped with a note when the last of each is empty, since gorm then declares no index. `autoCreateTime` and `autoUpdateTime` port to `autocreatetime` / `autoupdatetime`, keeping a `:milli` or `:nano` unit on an integer field, which the `orm` package stamps with the Unix time in that unit as gorm does; on a time field, where gorm ignores a unit and the `orm` package rejects one, the unit is dropped with a note. A `CreatedAt` or `UpdatedAt` field of a time or integer type that gorm stamps by name gets the flag spelled out (`autoCreateTime:false` ports as `autocreatetime:false`), so the ported model stamps it under either naming strategy; a field that keeps its gorm tag gets the flag appended to it. Read and write permissions keep gorm's meaning, which is also how the `orm` package reads the original gorm tag: `<-:false` and `->` become `readonly`, `->:false` with a `<-` becomes `writeonly`, and `->:false` alone, which gorm neither reads nor writes, becomes `readonly,writeonly`. `-:migration` becomes `nomigrate` (the field is read and written, but `AutoMigrate` never creates its column), and LiteORM's own `softdelete` and `nomigrate` keys, which the `orm` package also reads from a gorm tag, port as flags; `-` and `-:all` become `-`; any other ignore value, an empty one (`-:`) included, leaves the field as it is, as gorm reads it, and is dropped with a note. Three kinds of field keep their `gorm` tag, with a note, because the `orm` tag can't carry the setting and dropping it would build a different schema or change the writes: a field whose only unportable index option is a `where:` predicate (without it a unique index would be stricter) or the `composite:` of an unnamed index, whose name includes the table's, a field with a value containing a comma — `type:decimal(10,2)`, `default:'a,b'`, a `check:` expression — since `orm` tag options are separated by commas, and a field written on create only or update only (`<-:create`, `<-:update`), which the `orm` tag has no form for. The `orm` package reads all three natively from the gorm tag. A field that must be ported anyway, because an index option the `orm` package rejects rules out keeping its gorm tag, loses a comma-bearing value with a note and, if it was create-only or update-only, is written on both create and update, with a note. gorm's named check, `check:<name>,<expr>`, ports its expression, and the `orm` tag declares an unnamed CHECK, as the `orm` package does for the gorm tag. An escaped `\;` in a gorm tag value is a literal `;` and ports as one. An option given twice ports as its last value, as gorm reads it (`size:10;size:20` → `size:20`, `primaryKey;primaryKey:false` → no key), a `serializer:` wins over a `codec:`, and each `index` or `uniqueIndex` entry stays an index of its own. Apart from what the notes report, a ported model behaves as gorm treats the original; the port is about cleanliness and dropping the dependency. See `examples/gormport` for a model ported and run live.

## See also

- Examples: `examples/codegen`, `examples/queries`, `examples/gormport`.
- [Migrations](migrations.md) — `gen.FromDB` and `orm.IntrospectColumnTypes` share the same introspection.
- Full API: [`liteorm.org/gen`](https://pkg.go.dev/liteorm.org/gen) and [`liteorm.org/cmd/sqlc-gen-liteorm`](https://pkg.go.dev/liteorm.org/cmd/sqlc-gen-liteorm).
