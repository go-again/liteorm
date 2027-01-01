---
name: orm-models
description: Use when working with liteorm's declarative orm front-end — model structs and tags, AutoMigrate, the orm.Repo, associations (Load/Attach), hooks, or soft delete.
---

# orm models

Import `liteorm.org/orm`. A model is a struct with a `TableName() string` method and `orm:"..."` tags. Gorm `gorm:"..."` tags are read natively too, so existing gorm models work unchanged.

## Define a model

```go
type Post struct {
    ID        int64
    AuthorID  int64        `orm:"author_id"`
    Title     string
    Slug      string       `orm:"slug,unique"`
    CreatedAt time.Time    `orm:"created_at,autocreatetime"`
    UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
    DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
    Author    *Author      // belongs-to: FK author_id on Post (owner)
    Tags      []Tag        `orm:"m2m:post_tags"` // many-to-many via post_tags
    Comments  []Comment    // has-many: FK post_id on Comment (target)
    Meta      *PostMeta    // has-one: FK post_id on PostMeta (target)
}
func (Post) TableName() string { return "posts" }
```

Relation kinds, inferred from shape + where the FK is: **slice** → has-many (or `m2m:` → many-to-many); **non-slice struct/pointer** → belongs-to when the *owner* has the FK (`<field>_id`, so `Approver *User` joins on `approver_id`; without one `<target type>_id`, an error when another belongs-to joins on that column too), else has-one when the *target* has it (`<owner>_id`). Belongs-to is tried first (owner-first); a real miss is a hard error naming the columns. Override with `fk:`/`references:` (read against whichever side owns the key). In an `m2m:` of a type with itself the second junction column is named after the field (`Friends` → `friend_id`). A relation field with a gorm tag, and all of them under `GormNaming`, follow gorm's rules first: has-one before belongs-to, `<Field><PK name>` before `<Field>ID`. Inferred keys have two candidates, native `<snake name>_id` and gorm's `<Name>ID` column (`ALBSnippet` → `albsnippet_id` / `alb_snippet_id`; `GPU` → `gpu_id` / `gp_uid`): under the default strategy whichever exists on the key-holding model is used, and neither or both is an error naming both; under `orm.UseNamingStrategy(orm.GormNaming)` only gorm's is considered.

**Polymorphic** (`orm:"polymorphic:Owner"` on a slice → has-many, on a struct/pointer → has-one): the target carries `owner_id` + `owner_type` columns (derived from the `Owner` prefix), so one table is owned by several owner types. The type value defaults to the owner's table name; override columns with `polymorphicid:`/`polymorphictype:` and the constant with `polymorphicvalue:` (gorm spellings read too). Load/Count/AssociationOf are all auto-scoped to the owner type. Make `owner_id` `sql.NullInt64` so detach can null it. Forward-only — the inverse (`Toy.Owner` → User *or* Pet at runtime) is out of scope.

The tag is `column_name,opt,opt` — the first token is ALWAYS the column name (empty keeps the default: `orm:",pk"`). A first token that is an option (`orm:"pk,autoincrement"`, `orm:"type:text"`) is a schema error with a did-you-mean, raised before any DDL; `orm:"column:index"` names a column like an option. `orm:"type"` is a column named `type`. Common opts: `pk`, `autoincrement`, `unique`, `notnull`, `default:VALUE` (on a boolean field every spelling of true and false works on every backend, `true`, `1`, `'t'`, …; any other non-text default reaches the server verbatim, so write `default:(CURRENT_TIMESTAMP)` in parentheses, which MySQL requires), `omitzero` (with `default:`: an insert stores the default for a zero value and the field gets the stored value; on by default for `default:` in a **gorm** tag, off with `omitzero:false`; a pointer field takes it only when nil, so `new(false)` stores false; `default:null` stores NULL, on inserts only (a full `Update` stores the zero); server-computed defaults are read back, but not from a batch on MySQL; updates store the zero, and `query.Repo` inserts follow the same rules; on a single auto-increment key it needs no `default:` and means a set key is written and a zero one assigned, on by default for a key with a **gorm** tag, see below), `type:DDL` (on SQL Server also how values are bound: declare `datetime`, `smalldatetime`, `date`, `time`, `datetimeoffset`, `varchar(n)`; on MySQL `bigint unsigned` lets a `uint64` go above `math.MaxInt64`; `type:bytes`/`type:string`/`type:uint` are no SQL types but the column type of a `[]byte`/`string`/unsigned field, so a string field with `type:bytes` sorts by bytes on every backend; not writable on SQL Server), `size:N` (text length on MySQL/SQL Server, 255 when absent; `size:max` or negative = no limit; past the sized type's limit it renders the text type that holds it: >4000 `NVARCHAR(MAX)`, MySQL >16383 `MEDIUMTEXT`, >4194303 `LONGTEXT`; on `[]byte` fields and byte codecs `VARBINARY(N)` in bytes, `LONGBLOB`/`VARBINARY(MAX)` when absent: a `[]byte` key or indexed column needs it there; any other non-integer is a schema error, gorm tags included), `check:EXPR`, `index`, `index:name[:priority]`, `uniqueindex[:name[:priority]]`, `autocreatetime`, `autoupdatetime` (on a time field, or an integer one: Unix seconds, `:milli`/`:nano` for ms/ns; an insert stamps either only while it is zero, an update always stamps `autoupdatetime`; a declared type with fewer digits, `type:datetime(3)`, cuts the stamp to them, so declare what the column has: MySQL `type:datetime` is whole seconds; under `GormNaming` an untagged `CreatedAt`/`UpdatedAt` is stamped by name, `autocreatetime:false` opts out), `softdelete`, `tz:America/Chicago` (a time field whose zone-less column holds that zone's local time; the field holds the instant; see below), `m2m:join_table`, `fk:col`, `references:col`, `embedded`, `embeddedprefix:p` (alias `prefix:p`, also on an anonymous embed), `nomigrate` (read and written, but AutoMigrate never creates it and Diff/GenerateMigration never report it; gorm `-:migration`; not on a PK, the soft-delete column or an indexed field), `-` (skip: not a column, embed or association, also on an anonymous embed). An option repeated in one tag (any spelling: `codec`/`serializer`, `pk`/`primarykey`) takes its last value, in db, orm and gorm tags alike; each `index`/`uniqueindex` entry is its own index (bare `unique` is a flag: last value wins). An unknown orm option (`orm:"name,uniq"`) is a schema error naming model, field and option; gorm tags stay lenient. `query` refuses the model too, for reads and writes, as it does an `omitzero` without a `default:` or two fields with one column (but not a struct that only takes the result of `Raw` or `Into`). A flag value `false`/`off`/`no`/`0` turns an orm flag off; a gorm tag reads it as gorm does: any value but empty or `false` sets it (`autoCreateTime:0` stamps, `primaryKey:` is no key), and `index:`/`uniqueIndex:` entries declare nothing when the last of each is empty. A struct/`*struct`/`[]struct` field with `codec:`/`serializer:` is one column, not an association; so is one whose tag names a column (`db:"at"`, `orm:"at,…"`, `gorm:"column:at"`) or has a column option (`orm:",notnull"`, `gorm:"type:datetime"`; not `readonly`/`writeonly`/`->`/`<-`/`nomigrate`) with no relation option (`fk:`, `m2m:`, `polymorphic:`, …), and then a type that is neither a `sql.Scanner` nor a `driver.Valuer` is a model error naming the field: add a codec, or use a driver type that scans (`mssql.NullDateTime` instead of `civil.DateTime`). A slice of Scanners/Valuers (`[]sql.NullString`) is a slice column, not has-many. `netip.Addr`/`netip.Prefix`/`net.IPNet` fields, tagged or not, are columns: `inet`/`cidr`/`cidr` on Postgres (zero `Addr`/`Prefix` = NULL), a model error elsewhere without a codec. NULL reads into a pointer, slice, map or Scanner only (into a byte slice of any type, `net.IP`, `net.HardwareAddr`, `json.RawMessage` or your own `[]byte` type, as the nil slice, on every backend); into anything else, codec fields included, it is an error. Column name and key come from the first of `db` > `orm` > `gorm`; schema options from `orm`, else `gorm`. A `db` tag takes only `pk`, `autoincrement`, `noauto`, `codec:` — any other option (`db:"name,uniq"`) is a model error. A bare `int64 ID` with no tag is the auto-increment PK by convention; beside another `orm`/`db`-tagged `pk` it joins a composite key, but beside a gorm `primaryKey` field it is an ordinary column (as gorm reads it) unless tagged `pk` itself. `readonly` is never written; `writeonly` is never read (left out of the SELECT list, so a read leaves it zero; still filterable and pluckable). gorm permissions read as gorm reads them: `->` read-only, `->:false` unread and unwritten, `<-` writable, `<-:create` written by Create only (an Upsert conflict leaves it alone), `<-:update` by Update only. gorm `check:name,expr` declares an unnamed `CHECK (expr)`; `\;` in a gorm value is a literal `;`. An anonymous embed of an unexported struct type flattens its exported fields (not a `*unexported` embed). A nil `*Embed` reads/writes zero values; an auto timestamp inside it allocates the embed and is stamped. An outer field hides the field of the same name in an anonymously embedded struct, as in Go, and is the column. Any other two fields resolving to one column (any case: duplicate tags, two embeds side by side, a named embed, a colliding prefix) are a schema error naming both. A relation declared on an embedded struct belongs to the embedding model: its keys are inferred from the model's name and columns. A junction table's key columns take the referenced key's column type, explicit `type:` included. A `uint32` is a `BIGINT` (`INT` can't hold it); a new column that refers to an existing 32-bit or MySQL unsigned key takes the live key's type, so a constraint can be made.

**Column type of your own Go types**, first that says something: `type:` > codec > a `ColumnTypes() dialect.ColumnTypes` method on the type (`{Postgres: "JSONB", MySQL: "JSON"}`; an empty field = LiteORM's choice) > what `Value` returns (`int64` → integer column, text or JSON bytes → text, a `time.Time` → time column) > `GormDataType` > the Go kind. `Value` is called once per type on the zero value, then on a value of ones when that gives nil, an error or a panic, so it must not need set-up or have effects. A date type (`GormDataType` = `date`, pgx's `DateValue`) gets `DATE`. A `Value` on the pointer receiver counts only for a pointer field.

**Local time in a column**: `orm:"starts_at,tz:America/Chicago"` (also `gorm:"tz:..."`) on a `time.Time`, `sql.NullTime`, `sql.Null[time.Time]` or pointer: writes, reads, typed predicates/assignments, `Pluck`, `Min` and `Max` convert between the instant and that zone's wall clock, on every backend, over `mssql.WithLocation`/`postgres.WithTimestampLocation`/MySQL `loc`/SQLite `_timezone`. The column must have no zone: AutoMigrate makes it `TIMESTAMP` on Postgres, and reading a `TIMESTAMPTZ`/`DATETIMEOFFSET` column into it is an error. Schema errors: an unknown name, `Local`, a codec, a non-time field, a `type:` with a zone. Put the option on `Into`/`Raw` result structs too. Raw `Where` arguments and `PluckRaw` don't know the column: use a typed predicate. Without a system time zone database, `import _ "time/tzdata"`.

**Composite indexes**: fields sharing `index:name` (or `uniqueindex:name`) form one index, columns ordered by priority (`index:name:1`, default 10) then field order. A last `:desc` makes the column descending (`index:name:2:desc`, `index:name:desc`, `index::desc` for an unnamed index; `index:desc` is an error). `:nullsfirst` or `:nullslast` after the direction (`index:name:2:nullslast`, `index::desc:nullsfirst`; gorm tag: `nullsFirst`, `nullsLast`) places NULLs in a Postgres index, to match an existing index or an explicit `NullsLast()` order; on other databases it is `liteorm.ErrUnsupported`. A last `:length=<n>` (`index:name:2:length=40`, `index::length=40`) indexes the first n characters on MySQL/MariaDB (needed for `TEXT`/`BLOB` columns; `dialect.SchemaRules.IndexPrefixLength`) and is ignored elsewhere, so there a unique index covers the whole value. On a soft-delete model a unique index covers live rows only; a last `:includedeleted` (`uniqueindex:name:includedeleted`, `uniqueindex::includedeleted` for the column's own) makes it cover deleted rows too, so their values stay taken (gorm tag: `uniqueIndex:name,includeDeleted`; one member of a composite is enough; an error on a plain `index`). In gorm tags: `index:name,priority:1,sort:desc,length:40`, `uniqueIndex:name`, several `index:` entries per field. In the orm tag a standalone `priority:`/`where:` option is an error (use `index:name:priority`; `where:` needs the gorm tag). A name used as both unique and non-unique, a field twice in one index with different priorities, directions, places of NULLs or lengths, or an unsupported gorm index option (`expression:`, `type:`, …) fails schema resolution — before any DDL. `Schema.Indexes` lists the resolved set.

**Embedded IDs**: an `ID` in a struct embedded with a prefix (`Author Author `orm:"embedded,embeddedprefix:author_"``) is an ordinary column beside the model's own key; tag it `pk` to put it in a composite key. `AutoMigrate` and `Diff` refuse a table whose primary key has such a column when the model's key hasn't.

**Setting an auto-increment key**: `Create(ctx, &User{ID: 5})` ignores the 5 and stores the next key, unless the key is tagged `orm:"id,pk,omitzero"` has any gorm tag (`gorm:"primaryKey"`; off with `omitzero:false`), or has no tag at all beside a gorm-tagged column (embedded ones included; `gorm:"-"` and tags on relations or embeds don't count). Then every insert, of `query.Repo` too, writes a set key and leaves a zero one to the database, batches may mix both, and `Save` inserts a set key that has no row. An untagged `ID` in a model without gorm tags never is written. Tag it for seeds, imports and fixtures. `Omit("ID")` turns it off for a call. On Postgres set keys don't move the sequence: afterward run `SELECT setval(pg_get_serial_sequence('user', 'id'), (SELECT MAX(id) FROM "user"))`. On SQL Server the insert switches `IDENTITY_INSERT` on for its own batch (needs `ALTER` on the table).

**Counter outside the key** (`No int64 `orm:"no,autoincrement"`` beside a string or `noauto` key): an insert stores a set value and leaves 0 to the database, which is read back (an error on SQLite, which only generates the key). `Update`/`Save` write it when set, never a 0, and never on SQL Server, where `UpdateOnly(ctx, &v, "no")` gets the server's error. MySQL, MariaDB and SQL Server allow one auto-increment column per table.

**Composite primary key**: tag more than one field `pk` and the key spans all of them in declaration order (table-level `PRIMARY KEY (a, b)`; you assign the parts, except one tagged `autoincrement`, which the database generates when it is zero — on SQLite, which can't, that insert is an error). `Get`/`Update`/`Delete` then address a row by its whole key; `Get(ctx, a, b)` takes one value per column and a wrong count is a hard error. `Schema.PK` is the single-PK convenience (nil for composite); `Schema.PKs` is always the full ordered list. **Relations need a single key**: a relation is loaded and written by one key value per owner, so a has-many, has-one, many-to-many or polymorphic field on a composite-key model, and a belongs-to or many-to-many to one, is a schema error (`… has a composite primary key; a single-column one is required`) that fails the whole model's migration, unless `references:<col>` (m2m: `fk:<col>` for the owner) names one column. Name only a column that is unique on its own: rows that share the value are taken for one owner. A belongs-to on such a model works when its target has a single-column key. `AssociationOf` `Attach`/`Detach`/`Replace` of a has-many need a single-column key on the target. Otherwise query the children yourself with `query.Select`.

## AutoMigrate (additive only)

```go
_ = orm.AutoMigrate[Author](ctx, sess)
_ = orm.AutoMigrate[Post](ctx, sess)   // also creates the post_tags junction table

// A whole set, migrated in the given order (referenced tables first); options
// follow the models and apply to each.
_ = orm.AutoMigrateAll(ctx, sess, []any{Author{}, Post{}, Comment{}})
```

Creates a missing table (with its indexes + m2m junctions); syncs an existing one by `ADD COLUMN` and by creating model indexes the table has no equivalent of. It never drops or alters types — those are a reviewable migration (see the migrations skill). Unique indexes on soft-delete models are partial (`WHERE deleted_at IS NULL`; functional on MySQL 8.0.13+; plain on MariaDB/older MySQL, where a soft-deleted row's value can't be reused) so a soft-deleted row frees its unique key, and the soft-delete column gets a plain index. Existing indexes are matched by definition, not name — an equivalent one under any name is adopted; a superseded one (e.g. full vs partial unique) is reported by `orm.Diff`, never replaced automatically.

Renamed a model's table? Declare the old name — `func (Snippet) PreviousTableNames() []string { return []string{"alb_snippets"} }`, or `orm.AutoMigrate[Snippet](ctx, sess, orm.WithPreviousTableNames("alb_snippets"))` — and `AutoMigrate` renames the old table (data, ids, sequence, inbound FKs kept) instead of creating an empty one. A current table with rows, or several old tables present, is an error raised before anything changes. Refused while LOB stores or search sidecar tables exist under the previous table name (or an empty current table's name). Details in the migrations skill.

## Repo

```go
repo := orm.NewRepo[Post](sess)
```

| Method | Notes |
| --- | --- |
| `Create(ctx, *v)` | Insert; fires Before/AfterCreate; stamps autoCreate/autoUpdate times; PK read back, and so are `readonly` columns the database computes (not on MySQL/MariaDB: `Get` the row there). A `readonly` field without a column in the table needs `nomigrate`, or the insert fails. |
| `CreateWithRelations(ctx, *v)` | Insert `v` and the rows in its has-many/has-one/m2m fields; see Associations. |
| `Get(ctx, id)` | By PK, honoring the soft-delete scope and every Where/Filter/Scopes on the view (not its OrderBy/Limit/Offset); `ErrNoRows` if missing or out of view. Composite key: one value per column, `Get(ctx, a, b)`. |
| `GetMany(ctx, keys...)` | Batch get by a list of primary keys (one `WHERE pk IN (...)`); honors the soft-delete scope and every Where/Filter/Scopes (not OrderBy/Limit/Offset); single-PK only. No rows is an empty, non-nil slice, as with `Find` and every other list read. |
| `Find(ctx)` | All rows in the current scope. |
| `Update(ctx, *v)` | Non-key columns by PK; fires Before/AfterUpdate; bumps autoUpdate time. Returns `ErrNoRows` if no row matches (wrong PK, soft-deleted, or outside the view's Where/Filter/Scopes, which every write by key adds to the key). With no column to write (a key-only model, or Only/Omit leaving none) it writes nothing and succeeds when the row exists. |
| `Save(ctx, *v)` | Insert when any PK part is zero; else Update, and Insert instead when the insert writes the key (composite, `noauto`, or auto-increment with `omitzero`/in a gorm-tagged model) and it has no row. Fires only the hooks of the write that runs. A set key stamps `autoupdatetime` either way. Any other auto-increment key with no row, and a row that exists outside the view (soft-deleted, or left out by Where/Filter/Scopes) → `ErrNoRows`. Looks up, then inserts: concurrent first `Save`s of one key can give `ErrUnique`; use `Upsert` there. |
| `Upsert(ctx, *v, query.OnConflict(...).DoUpdate(...))` | INSERT … ON CONFLICT DO UPDATE in one statement over Create's column set (Only/Omit honored, `readonly` never written, the auto key only when set and `omitzero`); fires Before/AfterCreate; default update = written cols minus conflict cols, the primary key (the row keeps its own; `v` keeps the one it holds unless auto-increment), create-only (gorm `<-:create`) and `autocreatetime` cols (the row keeps its created time); a DoUpdate col outside that set errors. `.DoNothing()` ignores the conflict (portable INSERT OR IGNORE). `.Set(n.ToRaw("? + ?", n, n.Proposed()))` stores existing + inserted; then only the `Set` and `DoUpdate` columns change (add `DoUpdate("updated_at")` to stamp it). `.Filter(preds...)` updates the existing row only when it meets them, else `liteorm.ErrNoRows`, no After hooks, nothing written (not on MySQL/MariaDB, not in `UpsertMany`). Updating a row always stores the current time in an `autoupdatetime` column, whatever the struct holds. Repeats after a deadlock as `CreateIfAbsent` does; `UpsertMany` doesn't. |
| `CreateIfAbsent(ctx, *v, "user_id", "client_id")` | Insert unless a row with those unique columns is there; returns `created bool`, exactly one `true` for callers at the same time. One statement, no error on conflict; a row that is there is not read or changed, `v` keeps its key, After hooks don't run. A conflict on another unique column: `ErrUnique`, but `false` on MySQL/MariaDB. SQL Server needs the columns. Repeats its statement after a deadlock on a `*liteorm.DB`; in a transaction returns `ErrDeadlock`, so wrap that in `TransactionRetry`. |
| `FirstOrCreate(ctx, *v, conds...)` | Load the first row in the view (filters + OrderBy, not Limit/Offset) matching `conds`, or Create `v` as given if none (set scoped fields like the tenant yourself); returns `created bool`. |
| `FirstOrInit(ctx, *v, conds...)` | Same lookup as FirstOrCreate, or leave `*v` as its defaults and write nothing; returns `found bool` (non-persisting sibling of FirstOrCreate). |
| `FindInBatches(ctx, n, fn)` | Process matching rows in keyset chunks of `n` (calls `fn(batch []T)`); honors scopes + soft delete; single-PK only; a view's `Offset` skips rows once and its `Limit` caps the total (its `OrderBy` is ignored); stops when rows or the limit run out, or on `fn` error. |
| `UpdateOnly(ctx, *v, cols...)` | Partial update: write only the named columns (column or Go field name; an unknown name errors). An `autoupdatetime` column is written, with the current time, only when named. No column is an error. |
| `CreateMany(ctx, []*T, n)` | Insert in chunks of `n` (one multi-row INSERT each), capped per INSERT at 900 bound values on SQLite, 10,000 on Postgres/MySQL, 2,000 (and 1,000 rows) on SQL Server; `n <= 0` = one chunk up to the cap; per-row hooks; keys read back on RETURNING/OUTPUT dialects. All or nothing: on a `*liteorm.DB`, several chunks run in one transaction (a hook or DB error rolls back every chunk and resets generated keys); on a tx, the caller's tx. |
| `UpsertMany(ctx, []*T, n, query.OnConflict(...))` | `Upsert` in chunks, otherwise as `CreateMany` (create hooks per row, all or nothing), but no keys or server defaults are read back. Two elements with the same conflict values fail on Postgres/SQL Server. |
| `CreateManyIfAbsent(ctx, []*T, n, "slug")` | `CreateIfAbsent` for many: skips the rows that exist, returns how many it stored, all or nothing. Before hooks for every element, After hooks for the stored ones; a model with an After create hook goes row by row (and gets its keys), others get no keys. Two elements with the same conflict values: the first is stored, an error on SQL Server. |
| `Delete(ctx, *v)` | Soft delete (sets `deleted_at` in the row and in `*v`, so AfterDelete sees it) if the model has a soft-delete column, else hard DELETE. Fires Before/AfterDelete. Returns `ErrNoRows` if no row in the view matches. |
| `Where(...).DeleteMatching(ctx)` | Deletes every row the view's `Where`/`Filter`/`Scopes` match in one statement, returns the count. Soft (stamps `deleted_at` + `autoupdatetime`, live rows only) on a soft-delete model, else hard. No hooks. Unfiltered → `query.ErrUnfilteredWrite` (`Where("1 = 1")` for all). Errors with OrderBy/Limit/Offset/Only/Omit, a join scope, or `IncludeDeleted`/`OnlyDeleted` on a soft-delete model. |
| `ForceDelete(ctx, *v)` | Always a hard DELETE, whatever the soft-delete scope, but within the view's Where/Filter/Scopes. By condition: `query.Delete[T]`. |
| `Restore(ctx, *v)` | Un-soft-delete: clears `deleted_at` (row and `*v`) for the row by PK (reaches the deleted row) and bumps the autoUpdate time in the same UPDATE, fires Before/AfterUpdate; `ErrNoRows` if none, or outside the view's Where/Filter/Scopes; errors without a soft-delete column. |
| `Only(cols...)` / `Omit(cols...)` | Return a Repo view whose writes touch only / never the named columns (PK + auto-times still managed); an unknown name makes the write error. `Omit` also takes a relation field's name, so an insert goes ahead without what the field holds. Writes only: reads through the view load every column (project a read with `query.Select[T](sess).Project(...)`). |
| `Where/Filter/OrderBy/Limit/Offset` | Compose a view: every read applies all of it (delegates to the query builder), and `Update`/`UpdateOnly`/`Save`/`Delete`/`ForceDelete`/`Restore` add `Where`/`Filter`/`Scopes` to the key (`mine.Update(ctx, &v)` on another tenant's row → `ErrNoRows`) and error on an order, limit, offset, join or lock. `Create*` ignore the conditions; `Upsert*` on a view with conditions is an error unless `DoNothing`. `OrderBy` takes `query.OrderTerm`s: `query.Asc`/`query.Desc` of a typed column (checked against the model; NULL sorts as the smallest value on every backend, or place it with `.NullsFirst()`/`.NullsLast()`), or `query.RawOrderTerm("…")` for raw SQL, which keeps the server's own NULL order. Get/GetMany apply only Where/Filter/Scopes; FirstOrCreate/FirstOrInit add OrderBy. |
| `First/Count/Exists(ctx)` | Read finishers honoring the composed + soft-delete scopes. |
| `Scopes(scopes...)` | Apply reusable `orm.Scope[T]` filters (gorm Scopes). |
| `IncludeDeleted()` / `OnlyDeleted()` | Return a Repo view with that read scope (chain before Get/Find). Without a soft-delete column every call on an `OnlyDeleted()` view is an error, and `IncludeDeleted()` changes nothing. |

```go
live, _    := repo.Find(ctx)                  // excludes soft-deleted (default)
withDel, _ := repo.IncludeDeleted().Find(ctx)
onlyDel, _ := repo.OnlyDeleted().Find(ctx)

recent, _ := repo.Where("views > ?", 100).OrderBy(query.Desc(query.Col[time.Time]("created_at"))).Limit(10).Find(ctx)
n, _      := repo.Where("author_id = ?", id).Count(ctx)
some, _   := repo.Where("id IN ?", ids).Find(ctx) // a slice after IN is one parameter per element
// reusable scope: func(b *query.SelectBuilder[Post]) *query.SelectBuilder[Post]
mine, _   := repo.Scopes(Published, OwnedBy(id)).Find(ctx)

repo.Save(ctx, &p)                            // insert if key zero or absent (caller-assigned), else update
created, _ := repo.FirstOrCreate(ctx, &p, query.Col[string]("slug").Eq("hello"))
repo.UpdateOnly(ctx, &p, "title", "body")        // write only these columns
repo.Omit("internal_notes").Update(ctx, &p)   // write everything except this
```

## Associations — explicit eager load (N+1-safe, NO lazy load)

There is no lazy loading. To read rows with their relations, name them on the repository; each is one more batched query, whatever the number of rows:

```go
post, err := repo.Preload("Author").Preload("Comments", orm.LoadOrderBy(query.Asc(query.Col[int64]("id")))).Preload("Comments.Author").Get(ctx, id)
posts, err := repo.Where("views > ?", 100).Preload("Tags").Find(ctx) // also First, GetMany, FindInBatches, FirstOrCreate/FirstOrInit when found
err = orm.NewPreloader[Post](sess).With("Author").LoadOne(ctx, &post) // a row in hand; Load(ctx, posts) for a slice
```

`Preload` takes the paths and options of `Preloader.With` below. The view's filters, `IncludeDeleted` and row lock don't reach related rows. An unknown relation is an error before any query; a scope that projects without the primary key (or a belongs-to's foreign key) is an error too. `Count`, `Exists` and writes ignore it.

For rows you have already, load a relation with `orm.Load[Parent, Child]`, which runs ONE batched query per call regardless of parent count (split into one query per chunk of keys only past the 900-value bind cap). Every parent's field is replaced, so a re-load drops children or a belongs-to row that no longer match. A loaded to-many field without rows is an empty, non-nil slice (`[]` in JSON); nil means it was not loaded. A to-one field without a row is nil. It selects the child's read columns, as Repo reads do: a `writeonly` field stays zero and unmapped table columns are not fetched.

```go
posts, _ := repo.Find(ctx)
_ = orm.Load[Post, Author](ctx, sess, posts, "Author")    // belongs-to
_ = orm.Load[Post, Tag](ctx, sess, posts, "Tags")         // many-to-many
_ = orm.Load[Post, Comment](ctx, sess, posts, "Comments") // has-many
_ = orm.Load[Post, PostMeta](ctx, sess, posts, "Meta")    // has-one
// now posts[i].Author / .Tags / .Comments are populated
```

Loads skip soft-deleted related rows (every relation kind, and every `LoadPath` segment); pass `orm.LoadIncludeDeleted()` to include them — the load-side `IncludeDeleted()`. `AssociationOf(...).Count` also skips them. Keys match by value across Go types (`int64` PK ↔ `uint`/`int32`/`*uint`/`sql.NullInt16`/`sql.Null[int64]` FK; a `time.Time` key by instant, whatever its location); a nil/NULL FK loads nothing.

Filter/order the loaded children with `orm.LoadWhere("...", args...)` (raw SQL) and `orm.LoadOrderBy(query.Asc(col), ...)` (the terms of `OrderBy`, checked against the related model; `query.RawOrderTerm` for SQL), still one query, for every relation kind; in a many-to-many load qualify a column in raw SQL that the join table has too (`tags.id`). They don't impose a per-parent limit (top-N-per-parent needs a window/lateral query, not generated yet).

The field name is the Go struct field. For nested eager loads, walk a dotted path with `orm.LoadPath` — one batched query per segment, still N+1-safe:

```go
_ = orm.LoadPath[Post](ctx, sess, posts, "Author.Company")     // two levels, two queries
_ = orm.NewPreloader[Post](sess).With("Tags").With("Comments.Author").Load(ctx, posts)
_ = orm.LoadPath[Category](ctx, sess, roots, "Children.Children") // bounded-depth tree
```

A self-referential segment may repeat; depth equals the number of segments (no unbounded recursion). An unknown segment is a hard error. `LoadPath(ctx, sess, roots, path, orm.LoadIncludeDeleted())` and `Preloader.With(path, orm.LoadIncludeDeleted())` include deleted rows at every segment. `LoadWhere`/`LoadOrderBy` apply to the path's **last** segment only; order each level with its own `With`: `.With("Posts", orm.LoadOrderBy(query.Asc(query.Col[int]("rank")))).With("Posts.Comments", orm.LoadOrderBy(query.Asc(query.Col[int64]("id"))))`. Paths share their common levels, which load once.

An insert (`Create`, `Upsert`, `CreateMany`, `Save`/`FirstOrCreate` when they insert) writes one row and refuses, before any SQL, a model with a non-empty has-many/has-one/m2m field or a belongs-to struct whose foreign key is zero.

`repo.CreateWithRelations(ctx, &post)` inserts a **new** row with everything in its has-many/has-one/m2m fields, down to the leaves, in one transaction, and fills FKs and keys. It only inserts:

- has-many/has-one child: always inserted; a set key that is taken is `ErrUnique`.
- m2m target: zero key → inserted + linked; set key → linked only, must exist (`ErrNoRows`), its other fields ignored.
- belongs-to: not followed; set its foreign key first.
- `Omit` takes columns/relations of the root only; `Only` is an error. One statement per row, so use `Omit` + `CreateMany` for long lists.
- In a caller's transaction the structs keep their keys after a rollback: under `TransactionRetry` build them inside the callback.

Otherwise write the rows yourself in a transaction and call `repo.Omit("Comments").Create(...)`. An `Only` scope and every update skip the check.

Write a relation whose FK is not on the owner (has-many, has-one, or many-to-many) with the `orm.AssociationOf` handle — never cascade-saves, links by existing PKs:

```go
rel, _ := orm.AssociationOf[Post, Tag](sess, &post, "Tags")
_ = rel.Attach(ctx, &goTag, &dbTag) // m2m: insert junction rows (idempotent, transaction-safe)
n, _ := rel.Count(ctx)
_ = rel.Detach(ctx, &goTag)         // never deletes the row: m2m removes links; has-many nulls the FK
_ = rel.Replace(ctx, &dbTag)        // set becomes exactly the args; a link that stays is not written
_ = rel.Clear(ctx)
```

Owner and targets must already exist: `Attach` and `Replace`, and the function `orm.Attach`, return an error, before writing anything, when the owner or a target is nil or its key is zero; `Detach`, `Clear`, `Count` and `orm.Detach` return an error on a nil owner or nil target. A write that takes several statements runs in one transaction on a `*liteorm.DB` (a rejected link leaves none): any `Attach`/`Detach` over more targets than one statement can bind (~900 or more), each has-many/has-one `Detach`, and an m2m `Attach` of several targets on SQL Server (one statement per link there). For has-many/has-one, `Attach` sets each target's FK to the owner; `Detach`/`Clear` null the FK (column must be nullable), never deleting target rows. `Clear`/`Detach`/`Replace` detach soft-deleted targets too. `Replace` detaches what isn't in the list and links what is missing, so other join-table columns of the links that stay keep their values, and a `NOT NULL` has-many key is fine while nothing is detached. It runs in its own transaction on a `*liteorm.DB` (a failure keeps the old links and leaves the structs alone) and on the caller's transaction otherwise. Calls for one owner take turns through a row lock on its links (a Postgres role needs `UPDATE` on that table); on MySQL wrap contended ones in `TransactionRetry`. For has-one (to-one) `Replace` is the natural setter. Belongs-to is a single FK on the owner — set the field and `Update` the owner; `AssociationOf` errors on it. For a **polymorphic** relation, `Attach` also stamps `owner_type` and `Detach`/`Clear`/`Count` are scoped to it (one owner type never touches another's rows). `orm.Attach`/`orm.Detach` (sess, &owner, "Field", targets...) are the m2m case without a handle.

## Hooks

Implement the hook method on `*T`, or once on a struct that models embed, with that struct's event (`func (b *Base) BeforeCreate(ctx, ev *orm.Event[Base]) error`): `ev.Model` is then the model's own `Base`, and Go's promotion decides (the model's own method hides it; two bases side by side with one hook promote neither). Hooks are looked up at run time, so a method with the wrong signature is never called, with one `Warn` log line per model as the only sign: pin every hook with a compile-time assertion (`var _ orm.BeforeCreateHook[Post] = (*Post)(nil)`) so a wrong signature fails the build. The `*orm.Event[T]` carries `Sess` (the executing session) and `Model` (`*T`). Returning an error aborts the operation. Use a pointer receiver: a value-receiver hook still fires but runs on a copy, so its changes to the model are lost.

```go
func (p *Post) BeforeCreate(ctx context.Context, ev *orm.Event[Post]) error {
    if ev.Model.Slug == "" { ev.Model.Slug = slugify(ev.Model.Title) }
    return nil
}
var _ orm.BeforeCreateHook[Post] = (*Post)(nil) // compile-time pin: a mis-signed hook fails the build
```

Available (interface in parentheses, for the pin): `BeforeCreate` / `AfterCreate` (`BeforeCreateHook[T]` / `AfterCreateHook[T]`), `BeforeUpdate` / `AfterUpdate` (`BeforeUpdateHook[T]` / `AfterUpdateHook[T]`), `BeforeDelete` / `AfterDelete` (`BeforeDeleteHook[T]` / `AfterDeleteHook[T]`), the write-common `BeforeSave` / `AfterSave` (`BeforeSaveHook[T]` / `AfterSaveHook[T]`, both create and update), and `AfterFind` (`AfterFindHook[T]`, fires after a repository read hydrates a row, and for every related row `Load`/`LoadPath`/`Preloader` read: once per row however many parents it has, its own loaded relations first, never for the parents given; an error fails the load; don't load relations inside it, since that runs a query per row and never ends when two models' hooks load each other) — each `(ctx, *orm.Event[T]) error`.

## Soft delete

Declare a nullable time field (`sql.NullTime`, `*time.Time` or `sql.Null[time.Time]`) with the `softdelete` tag:

```go
DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
```

Then `Delete` soft-deletes, reads exclude deleted rows by default, and `IncludeDeleted()`/`OnlyDeleted()`/`ForceDelete` give the explicit opt-outs.

## Pitfalls

- No lazy loading: accessing `post.Comments` without first calling `orm.Load` gives an empty/zero value, not the rows.
- A soft-delete column must be a nullable time (`sql.NullTime`, `*time.Time`, `sql.Null[time.Time]`, or the like over a type of your own, `*LocalTime`) with the `softdelete` tag and no codec. Any other type, a plain `time.Time` included, is a schema error (a zero `time.Time` is not NULL, so every new row would read as deleted). A `gorm.DeletedAt` field, also in an embedded `gorm.Model`, is one without the tag; `softdelete:false` makes it an ordinary column. Two soft-delete columns, a `zeroValue:` on it, the numeric `DeletedAt` of gorm's softdelete plugin and the `Version` of its optimisticlock plugin (use an `int64` and `repo.Where("version = ?", read).Update`) are schema errors.
- Default reads hide soft-deleted rows; use `IncludeDeleted()`/`OnlyDeleted()` when you need them.
- Changing `TableName()` without declaring `PreviousTableNames()` leaves the data in the old table and creates an empty new one.
- Nested eager loading uses a dotted path (`orm.LoadPath` / `Preloader.With("A.B")`), one batched query per segment — not lazy traversal. A single `orm.Load` still loads one relation level.

## Deeper

- Guide: [../../docs/guides/orm.md](../../docs/guides/orm.md) · [associations](../../docs/guides/associations.md)
- API: https://pkg.go.dev/liteorm.org/orm
