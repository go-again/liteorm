---
name: porting-from-gorm
description: Use when migrating a gorm codebase to liteorm — running models on gorm tags as-is, rewriting them to native orm tags, and adjusting for what differs.
---

# Porting from gorm

liteorm's `orm` front-end reads `gorm:"..."` struct tags natively, so most gorm models run unchanged. Rewriting to native `orm:"..."` tags is optional cleanup that drops the gorm dependency; the porter keeps each tag's gorm meaning and notes what the orm tag can only approximate. The behavioral differences (explicit loading, soft-delete scopes) are the part that needs attention.

## Step 1 — it probably already works

Point the orm Repo at your existing gorm-tagged struct:

```go
type User struct {
    ID    uint   `gorm:"primaryKey"`
    Email string `gorm:"column:email;uniqueIndex;not null"`
}
func (User) TableName() string { return "users" }

_ = orm.AutoMigrate[User](ctx, db)
_ = orm.NewRepo[User](db).Create(ctx, &u)
```

Gorm tags are translated by the same resolver the orm tag uses, column names included.

**Names.** The gorm rule is per field: a field that carries a `gorm:` tag (without `column:`) is named exactly as gorm names it (``TLSMode string `gorm:"not null"` `` → `tls_mode`) under either naming strategy, also next to an `orm`/`db` tag that names no column. Every untagged field, including those in embedded structs, uses the active strategy, which is liteorm's native naming by default (`APIKey` → `apikey`, where gorm has `api_key`). So untagged fields of an unported gorm model need `GormNaming` or an explicit name (`orm:"api_key"`):

```go
orm.UseNamingStrategy(orm.GormNaming) // once at startup, before any model is used
```

`GormNaming` reproduces gorm's default `NamingStrategy` for every model: columns, and gorm's plural table names (`ALBSnippet` → `alb_snippets`, `HAProxyHTTPSRule` → `ha_proxy_http_s_rules`, `Person` → `people`). Under the default `NativeNaming`, table names stay singular native snake_case: give each model a `TableName()` (as above) — table names do not follow gorm tags. `orm.NativePluralNaming` is not gorm-exact (`albsnippets`).

**Relation keys.** A relation field with a gorm tag, and every relation under `GormNaming`, joins on what gorm joins on: has-one before belongs-to (belongs-to first for a type related to itself), `<Field><PK>` then `<Field>ID` (`Country` keyed by `Code` → `CountryCode`), `references:` alone, Go names in `joinForeignKey`/`joinReferences`, a self many-to-many's second column after the field (`Friends` → `friend_id`). An untagged field under native naming: `<field>_id` on the owner, else `<target type>_id` on the owner (an error when another belongs-to joins on that column), else has-one. A key inferred from a name has a native and a gorm candidate (`ALBSnippet` → `albsnippet_id` / `alb_snippet_id`; `GPU` → `gpu_id` / `gp_uid`, since gorm names it like a field `GPUID`). Under the default strategy whichever exists on the key-holding model wins; neither or both is an error naming both (fix with `fk:`). Under `GormNaming` only gorm's candidate counts. Both keys must hold the same kind of value: gorm converts an `OwnerID string` that refers to a `uint` key, LiteORM returns an error from the load and the write, so change one of the types.

**Safety net.** If a model resolves a field to one naming (`apikey`) while the live table has the other (`api_key`), `AutoMigrate` returns an error naming the field and both columns and runs no DDL on that table; `GenerateMigration` emits it as a `-- naming collision` comment. That is what catches an untagged field you forgot. Fix by naming the column (`orm:"api_key"`) or switching strategy — never by letting it add the column. A live column already mapped by another field of the model is not a collision.

## Step 2 — rewrite to native tags (optional, drops gorm dep)

`gen.PortSource` rewrites `gorm:"..."` → `orm:"..."` on Go source, and `gorm.DeletedAt` → `*time.Time` + a `soft_delete` tag.

```go
out, notes, err := gen.PortSource(src /* []byte of the model file */)
// out = rewritten source; notes = dropped/unsupported tag keys + import hints
outs, notes, err := gen.PortPackage(files /* map[file name][]byte, one package */)
```

Port a package's model files together with `PortPackage`: a `Base` in its own file is only resolved when the porter sees it, and the structs embedding it are only recognized as models then. Leave out files with DTOs, scan targets and tool parameters: the porter takes any struct for a model. At the end build and vet with every `//go:build` tag the repo uses; files behind one aren't compiled otherwise. Types from other packages are reported in `notes`.

Then `goimports -w` the result: the port leaves `gorm.io/gorm` unused and needs `database/sql`. The porter only edits tag literals and the one field type, and adds `TableName()` methods; all other formatting is preserved. Apart from what `notes` reports, the ported model behaves as gorm treats the original.

The output keeps gorm's names (the ported model has no gorm tags apart from the kept ones below, so it would otherwise get native names): rewritten column tags start with gorm's column (`TLSMode` + `gorm:"not null"` → `orm:"tls_mode,notnull"`) while embedded and relation fields get options only (`orm:"embedded,embeddedprefix:home_"`, `orm:"fk:CompanyID"`), a field with an `orm` tag beside its `gorm` tag keeps one `orm` key with the gorm options merged in (the existing `orm` tag wins a conflict: its column name, an option it sets, a `-` on either side), untagged column fields gain `orm:"<gorm column>"` where it differs (`APIKey` → `orm:"api_key"`), a struct field is a relation or a column as `orm` reads its original gorm tag (`column:` or a column-only option such as `type:`/`not null` makes it a column unless `foreignKey`/`many2many`/… is beside it; untagged, a local struct is a relation unless the source gives it `Scan`/`Value`), relations (not embedded or serialized fields) gain `fk:<gorm key>` where liteorm would infer another, and each model gains `func (T) TableName() string` returning gorm's table (`ALBSnippet` → `"alb_snippets"`) unless it declares one or inherits one through an anonymous embed (gorm used that one; a note says so). Untagged fields whose types are declared elsewhere are listed in `notes` with their gorm column instead. A struct that anonymously embeds a model-like base (`struct{ Base; APIKey string }`) is a model. The anonymously embedded base gets gorm column names but no `TableName()` (embedders would inherit it), plus a note when it is model-like or a relation target; a relation target gets one only when every embedder has its own. A struct flattened by a named `gorm:"embedded"` field still gets one when it is a table. A struct stored through `serializer:` is not a table: no `TableName()` and its untagged fields keep their names, though its gorm tags are rewritten.

Tag translation (a sample):

| gorm | orm |
| --- | --- |
| `primaryKey` | `pk` (an untagged `ID` beside a gorm `primaryKey` field is no key, read natively or ported) |
| `autoIncrement:false` or `autoIncrement:` on a key | `noauto` (caller-assigned) |
| a single integer key, tagged or by its name `ID` | `omitzero`: an insert writes a key that is set, as gorm does. A kept gorm tag on the key does the same (`omitzero:false` turns it off), and so does a kept untagged `ID` beside a gorm-tagged column; in a model with no gorm-tagged column (tags on relations and embeds don't count) set keys are ignored: tag the key `gorm:"primaryKey"` when seeds, imports or tests set keys |
| any other flag set to `false` or an empty value (`not null:false`, `unique:`) | dropped: it is off, as gorm reads it, in a gorm tag read natively too |
| a flag with any other value (`autoCreateTime:0`, `notNull:off`, `primaryKey:no`) | the flag, set (`autocreatetime`, `notnull`, `pk`): gorm sets a flag for any value but an empty one and `false`, while an orm tag reads `0`/`off`/`no` as off |
| `column:x` | `x` (the column name, always the first token of a column field's tag) |
| (no `column:`) | gorm's column name, e.g. `tls_mode` for `TLSMode` |
| `unique` / `uniqueIndex` (unnamed) | `unique` |
| `uniqueIndex:n` / `uniqueIndex:n,priority:p` | `uniqueindex:n` / `uniqueindex:n:p` |
| the same on a model with `gorm.DeletedAt` | `uniqueindex::includedeleted` / `uniqueindex:n:p:includedeleted` (gorm's index covers deleted rows) |
| `index:n,priority:p,sort:desc` / `index:,sort:desc` | `index:n:p:desc` / `index::desc` |
| `index:n` / `index:n,priority:p` | `index:n` / `index:n:p` |
| `index:` / `uniqueIndex:` entries when the last of each is empty | dropped with a note: gorm declares no index (`index:;index:n` keeps both) |
| `where:` index predicate, or `composite:` of an unnamed index (the field's only unportable index option) | the field keeps its gorm tag (read natively), with a note |
| a value containing a comma (`type:decimal(10,2)`, `default:'a,b'`, `check:a IN (1,2)`) | the field keeps its gorm tag (read natively), with a note; orm tag options are comma-separated |
| `check:<name>,<expr>` (gorm's named check) | `check:<expr>`, with a note: the CHECK is declared unnamed (the orm package does the same for the gorm tag) |
| `\;` inside a value (`default:'a\;b'`) | a literal `;` (`default:'a;b'`) |
| an option given twice (`size:10;size:20`, `primaryKey;primaryKey:false`) | its last value, as gorm reads it (`size:20`; no key); a `serializer:` beats a `codec:`; each `index`/`uniqueIndex` entry stays an index |
| `index:n,length:9` | `index:n:length=9` (unnamed: `index::length=9`): a prefix index on MySQL/MariaDB, the whole column elsewhere |
| other index options (`type:`, `expression:`, `class:` other than `UNIQUE`) | dropped with a note — orm rejects them in either tag; declare that index in a migration |
| `not null` | `notnull` |
| `default:v` | `default:v,omitzero`: an insert stores the default for a zero value and reads it back into the field, as gorm does (a kept gorm tag does the same; `omitzero:false` turns it off) |
| `size:n` / `type:t` / `check:e` | `size:n` / `type:t` / `check:e` (`size:max` or a negative size = no limit, any other non-integer is a schema error, in either tag; no `size:` = 255 characters on MySQL and SQL Server, where gorm has no limit; the porter's notes list such fields; on a `[]byte` `size:n` is `VARBINARY(n)` on MySQL as in gorm, and on SQL Server, where gorm makes `VARBINARY(MAX)`); `type:bytes`/`string`/`uint` give the column type of a `[]byte`/`string`/unsigned field as in gorm, while `type:int`/`float`/`bool`/`time` are taken as SQL types: drop them |
| a Go type with `GormDBDataType` (`datatypes.JSON`, …) | the method isn't called; the column follows what `Value` returns (text for JSON), and `AutoMigrate` logs a warning when it creates such a column. Name the type with `type:`, or with a `ColumnTypes()` method on a type of your own. Existing tables work as they are |
| `<-:false` / `->` (read-only) | `readonly` |
| `->:false;<-` (not read) | `writeonly` |
| `->:false` alone (gorm neither reads nor writes it) | `readonly,writeonly`, with a note |
| `<-:create` / `<-:update` / `->:false;<-:create` (create-only or update-only write) | the field keeps its gorm tag (read natively: written on create only / update only), with a note; ported anyway (an unportable index option forces it) it is written on both, with a note |
| `-` / `-:all` | `-` |
| `-:migration` | `nomigrate` (read and written; `AutoMigrate` never creates the column) |
| `soft_delete` / `nomigrate` (LiteORM's keys, which the orm package also reads from a gorm tag) | the same flags |
| `-:` / any other `-:<value>` (gorm leaves the field alone) | dropped, with a note: the field stays an ordinary column |
| `autoCreateTime` / `autoUpdateTime` (`:milli` / `:nano`) | `autocreatetime` / `autoupdatetime`, keeping the unit on an integer field (stamped with the Unix time in s / ms / ns, as gorm does); a unit on a time field is dropped with a note (orm rejects it there) |
| untagged `CreatedAt` / `UpdatedAt` (time, `type LocalTime time.Time` whatever its `Value` returns, or integer; gorm stamps them by name, except a type stored as text) | `autocreatetime` / `autoupdatetime` added, so the port stamps under either naming strategy (orm stamps them by name only under `GormNaming`); `autoCreateTime:false` → `autocreatetime:false` |
| `many2many:t` | `m2m:t` |
| `foreignKey:c` / `references:c` | `fk:c` / `references:c` |
| `serializer:json` (or `gob`, `unixtime`, a registered codec) | `codec:json`. On a primary key only a codec that says it is deterministic: `json`, `text`, `unixtime`, your own with `codec.MarkDeterministic`; its foreign keys need the same codec. An app's own serializer for `MarshalText` types is `codec:text`; check what it stored for a zero value |
| `gorm.Model` embed (also through a local alias, `type M = gorm.Model`) | left in place and reported with a base struct to declare in its stead (`type Model struct`, `ID uint`, timestamps, soft delete) |
| `gorm.DeletedAt` (also through a local alias) | `*time.Time` + `soft_delete`; an alias declaration is left for you to remove |

## Step 3 — adjust for what differs

| gorm | liteorm |
| --- | --- |
| Nested create: `db.Create(&order)` also inserts `order.Items` | An insert writes one row. A non-empty has-many/has-one/m2m field, or a belongs-to struct with a zero foreign key, is an error naming the field, before any SQL. `repo.CreateWithRelations(ctx, &order)` inserts the row and its has-many/has-one/m2m rows. Unlike gorm it only inserts: a child whose key is taken is `ErrUnique` (gorm steals it from its owner), an m2m target with a set key must exist, and a belongs-to is not followed, so create it first and set its key. For batches or updates: `repo.Omit("Items").Create(ctx, &order)` in a `liteorm.Transaction`, then the items with their foreign key set. |
| `Where("id IN ?", ids)` / `IN (?)` / `NOT IN ?` with a slice | The same text works. Differs: `NOT IN` an empty slice matches every row (gorm's `NOT IN (NULL)` matches none), and a slice bound to a `?` that is not after an `IN` is one value (an array for `= ANY(?)` on Postgres). |
| `gorm.Config{NowFunc: now}`, `db.NowFunc()` | `liteorm.WithClock(now)` as an `Open` option, `db.Now()` / `tx.Now()`. Without it LiteORM stamps UTC, gorm local time. |
| `func F(db *gorm.DB)`, called with a database or a transaction | `F(ctx context.Context, db liteorm.Session)`. When `F` calls `db.Transaction` itself, `liteorm.Transactor`: a `Session` that can begin a transaction, implemented by `*DB` and `*BoundTx`. |
| `db.Transaction(fn, &sql.TxOptions{…})`, `tx.Transaction(fn)` | `liteorm.Transaction(ctx, db, fn, liteorm.TxOptions{IsoLevel: …})`; on a `*BoundTx` it is a savepoint, as in gorm, and any option there is an error. |
| Packages still on gorm that call ported ones in one transaction | Let LiteORM open the pool and open gorm on `sqlite.SQLDB(db)` (or `mysql`/`mssql`). In gorm's `Transaction`, `ltx, err := sqlite.WrapTx(db, tx.Statement.ConnPool.(*sql.Tx))` and pass `ltx`, a `*BoundTx`; gorm ends it. On Postgres gorm needs a pool type that begins with pgx: copy `examples/withgorm/bridge.go`. Don't write a backend of your own for this. On MySQL gorm's `RowsAffected` then counts matched rows, not changed ones. |
| A function that rolls back after `ErrDuplicatedKey` and goes on outside the transaction | Put the insert in its own `liteorm.Transaction(ctx, db, …)`, test `errors.Is(err, liteorm.ErrUnique)` after it and go on with `db`: works on every backend and lets the function take a `liteorm.Transactor`. Or `CreateIfAbsent`. |
| `Where(&User{Admin: true})`, `Where(map[string]any{…})` | No struct or map conditions. One typed predicate per column: `Filter(query.Col[bool]("admin").Eq(true))`; optional ones in a `[]query.Predicate`. gorm skipped zero fields, so check what the caller meant by `false`/`0`/`""`. |
| `Find(&us)` into `[]User` or `[]*User`, `First(&u)` | `Find` returns `[]T`, `Get` a `T` (missing row: `ErrNoRows`). For pointers take `&us[i]`. |
| `Update("nick", nil)` | `query.Update[T](db).Set(query.Col[*string]("nick").ToNull())` with `Where("1 = 1")` for all rows. A plain field needs `liteorm.WithNullAsZero(true)` or `default:null` for it (then `query.Col[string]("nick").ToNull()`), and is refused otherwise, as is a `not null` column. |
| `res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&v); res.RowsAffected == 1` | `created, err := repo.CreateIfAbsent(ctx, &v, "user_id", "client_id")` (`query.Repo`: `InsertIfAbsent`). Name the key's columns: SQL Server needs them. gorm also runs `AfterCreate` for a skipped row, `CreateIfAbsent` doesn't. Without the answer: `Upsert(ctx, &v, query.OnConflict("k").DoNothing())`. |
| `Clauses(clause.OnConflict{DoUpdates: clause.Assignments(…gorm.Expr("t.n + EXCLUDED.n"))}).Create(&slice)` | `n := query.Col[int64]("n")`; `repo.UpsertInBatches(ctx, vs, query.OnConflict("k").Set(n.ToExpr("? + ?", n, n.Proposed())), 0)`. One form replaces the per-dialect `EXCLUDED`/`VALUES()` strings. No keys read back; two elements with the same conflict values fail on Postgres/SQL Server. |
| `CreateInBatches` / `Create(&slice)` sets every key | Not on MySQL/MariaDB: **the keys stay zero**. `Create` per row in a transaction when they are needed. |
| `db.DB()` + `Ping()`, `Migrator().HasTable`, `HasConstraint` | `db.Ping(ctx)`; `orm.IntrospectTables(ctx, db)`, `orm.IntrospectColumns(ctx, db, table)`; `orm.IntrospectForeignKeys(ctx, db)[table]`, each with `Name` (`""` on SQLite). |
| `gorm.Config{Logger: …}`: failed and slow statements on the console | `log/slog`, statements at `Debug` (`liteorm.WithLogger`), so failures aren't logged by default. `AutoMigrate`'s index notes are at `Info`/`Warn` and reach `slog.Default()`, standard error, without it. Log failed/slow ones from a `liteorm.WithObserver` (`ev.Err`, `ev.Duration`). |
| A condition kept in a variable, `cond := db.Where("data ->> 'sub' = ?", id)`, or passed to a helper as `func(*gorm.DB) *gorm.DB` | A `query.Predicate`: `cond := query.RawPredicate("data ->> 'sub' = ?", id)`, combined with typed ones by `query.And`/`Or`/`Not`, then `Filter(cond)` on each select, update and delete. Don't pass SQL text and its arguments around. |
| `.Or("b > ?", y)` | `Filter(query.Or(typed, query.RawPredicate("b > ?", y)))`, or one `Where` with the `OR` in it. |
| `Where("email", v)` (equality shorthand) | `Where("email = ?", v)`. The bare name is sent as the whole condition and only the driver complains. |
| `row := KV{Key: k}; db.First(&row)` adds the filled key as a condition | Nothing is read from a destination: `repo.Get(ctx, k)`. Search for `First(&x)` without a condition, since the ported read silently returns the first row of the table. |
| `Clauses(clause.Locking{Strength: "UPDATE"})`, left out on SQLite | `query.Select[T](tx)….ForUpdate()`, a build error on SQLite unless the database is opened with `liteorm.WithOptionalRowLocks(true)`, which leaves the lock out there as gorm does. Pass it to every `Open` of an app for SQLite and a server; no feature check at the queries. `Exists` takes the lock too; `Count` with one is an error, where gorm sends `SELECT count(*) … FOR UPDATE` (Postgres refuses that): lock with `query.Pluck` of the key and use `len`. |
| `Clauses(clause.Returning{})` on `Update`/`Delete` | `query.Update[T]…Returning(ctx)` / `query.Delete[T]…Returning(ctx)` return the rows. |
| `BeforeCreate` on an embedded base struct (a UUID key) | Runs for every model that embeds it, as in gorm, with the base's event: `func (b *Base) BeforeCreate(ctx context.Context, ev *orm.Event[Base]) error`. A model's own `BeforeCreate` hides it, as in gorm. |
| A base query kept in a variable and extended per read | `query.Select` builders are changed in place, so conditions pile up. Build each from a function; `orm.Repo` views are copies. |
| Lazy association loading | None. Name the relation with `Preload`, or call `orm.Load[P,C](ctx, sess, parents, "Field")` on rows you have — it's N+1-safe (one query per call). |
| `tx.Where("id = ?", id).Preload("A").Preload("B.C").First(&x)` | `x, err := orm.NewRepo[X](tx).Preload("A").Preload("B.C").Get(ctx, id)`; the same `Preload` before `Find`, `First`, `GetByKeys`, `FindInBatches`. One batched query per relation. |
| `Preload` on a `query.Select` (joins, locks) or for a row read before | `orm.NewPreloader[X](tx).With("A").With("B.C").LoadOne(ctx, &x)`, or `.Load(ctx, xs)` for a slice. No helper that puts one row in a slice. |
| `Unscoped().Preload("A")` includes deleted `A`s | `repo.IncludeDeleted()` reaches the rows of `X` only: `Preload("A", orm.LoadIncludeDeleted())`. |
| `Preload("A.B", func(db) { return db.Order(…).Where(…) })` | `Preload("A.B", orm.LoadOrderBy("rank"), orm.LoadWhere("…", v))`: the options apply to the last level, so an order of `A` is a `Preload("A", …)` of its own. Works for many-to-many too. |
| `db.Raw("… ?", v)`, `db.Exec("… ?", v)` | `query.RawWithMarkers[T]`, `query.ExecWithMarkers`. `query.Raw` and `db.ExecContext` take native placeholders, so a `?` that works on SQLite and MySQL fails on Postgres and SQL Server. |
| `Where("a = @n OR b = @n", sql.Named("n", v))`, or a map or struct for `@n` | No named arguments: one `?` for each, `Where("a = ? OR b = ?", v, v)`. |
| `Limit(-1)`, `Offset(-1)` | An error; don't call it. `Limit(0)` returns no rows. |
| `Where("tenant = ?", t).Save(&x)` / `.Updates(&x)` / `.Delete(&x)` on a struct with its key | The same on a view, `repo.Where("tenant = ?", t).Save(ctx, &x)`: the condition joins the key and no match is `ErrNoRows` (test for it instead of `RowsAffected == 0`). gorm's `Save` falls back to an upsert without the condition and overwrites the row after all; LiteORM's doesn't. An `Order` or `Limit` on such a view is an error. |
| `Where("order_id = ?", id).Delete(&Item{})` | `orm.NewRepo[Item](db).Where("order_id = ?", id).DeleteMatching(ctx)`: soft on a soft-delete model, returns the count, fires no hooks. With `Unscoped()`: `query.Delete[Item](db)`, which removes the rows **for good** on any model. |
| `clause.AssignmentColumns([]string{"name", "updated_at"})` with `UpdatedAt` set stores the struct's time | `DoUpdate("name", "updated_at")` stores the current time, as every update does; `.Set(u.ToExpr("?", u.Proposed()))` stores the struct's. Inserts keep a set `UpdatedAt` in both. |
| `Update`, `Updates` and `Select(…).Updates` always write `UpdatedAt` | `repo.Updates(ctx, &u, "name")`, a `Select` scope and `query.Update` write the named columns only: name `"updated_at"` too (it gets the current time), or `.Set(query.Col[time.Time]("updated_at").To(db.Now()))`. A silent difference, so go through every partial update. `repo.Update` and `Save` stamp it. |
| `post.Author = other; db.Save(&post)` changes the author: gorm copies the struct's key to the foreign key field and inserts a new struct | The foreign key field decides, the struct is ignored: `post.AuthorID = other.ID`. Silent on an update; an insert with a zero key and a set struct is an error. Search for assignments to relation fields. |
| `Save` of a new row with a set key from several goroutines never fails (`ON CONFLICT … DO UPDATE`) | `Save` looks the row up and then inserts, so all but one can get `ErrUnique`: `repo.Upsert(ctx, &v, query.OnConflict("id"))`. |
| `Association("Tags").Append` also sets the owner's `UpdatedAt` | `Assoc`/`Attach` write the link only; `repo.Updates(ctx, &u, "updated_at")` stamps the owner. |
| `gormigrate` migrations | `migrate.NewGoMigrator(db, migrate.WithHistoryTable("migrations", "id")).Up(ctx, migs)`: same table, same names, `Up(ctx, db liteorm.Transactor)` for `Migrate(tx *gorm.DB)`. `InitSchema` → `WithInitialSchema(migrate.GoMigration{Name: "SCHEMA_INIT", …})`, which leaves a database that has tables alone. Unknown names in the table are an error without `WithUnknownNamesAllowed()`. |
| `AutoMigrate` adds foreign key constraints | None. On a new database a child of a missing parent is accepted. `orm.WithForeignKeys()` covers belongs-to fields only. A `constraint:` in a tag creates the one of its field with `OnDelete`/`OnUpdate`, on has-many and many-to-many too: a has-many whose model has no belongs-to back needs both models in one `AutoMigrateAll`, parent first (else an error). An existing table is left alone with a warning; `orm.WithMissingForeignKeys()` adds what it lacks on the servers, as gorm does. On SQLite that is an error, so a migration that copies a table there must copy its constraints. |
| `AutoMigrate(&User{})` also makes the tables of the models `User` refers to | Only the tables of the models passed, and the join tables of their many-to-many relations: pass every model to `AutoMigrateAll`. |
| `TableName()` of `"audit.events"` (schema and table) | Quoted as one name. Use a connection whose default schema it is. |
| `foreignKey:TenantID,UserID`, or `many2many` between composite keys | A schema error, for `AutoMigrate` too. Tag the field `gorm:"-"`, read the rows with a condition on both columns, and give a join table its own model. |
| Polymorphic `OwnerID string` for owners with an integer key | An error. Give `OwnerID` the key's type. |
| MySQL `TIMESTAMP` column holding a zero `time.Time` as `0000-00-00` | LiteORM sends `0001-01-01`: error 1292 in strict mode. Make the field a `*time.Time`. |
| Constraint names `fk_<table>_<field>`, or the one in `constraint:fk_x,OnDelete:CASCADE` | Under `GormNaming` the same, on every backend, so a migration that says `DROP CONSTRAINT fk_orders_customer` finds it. Under the default naming the database names the constraint, and a `DROP CONSTRAINT IF EXISTS` by gorm's name does nothing without an error: look for such statements. An `orm` tag can't name one, so a model ported to `orm` tags gets the `fk_<table>_<field>` form. Existing constraints match by columns and keep their names. |
| SQLite: `foreign_keys` off, no busy timeout | `sqlite.Open` sets `foreign_keys` on and a `busy_timeout` of 5 s. Old rows may break the constraints: `?_pragma=foreign_keys(0)` keeps them unchecked. |
| A test sets `db.Error = errors.New(…)` to make the next call fail | No such field. Use a handle that is closed: every statement on it fails. |
| Soft delete hidden automatically + `Unscoped()` | Default reads also hide deleted rows, but the opt-outs are explicit: `IncludeDeleted()` / `OnlyDeleted()` / `ForceDelete`. |
| `gorm.DeletedAt` field type, left as it is | A soft delete, by its type alone (`gorm.Model`'s too). `softDelete:false` makes it an ordinary column: `Delete` then removes the row. `zeroValue:` on it, and the numeric `DeletedAt` of `gorm.io/plugin/soft_delete`, are schema errors: a live row is one with NULL. |
| `gorm.DeletedAt` field type, ported | `*time.Time` with the `soft_delete` tag: same JSON (`null` or the time; `sql.NullTime` marshals to an object). `x.Valid` → `x != nil`, `x.Time` → `*x`, `gorm.DeletedAt{}` → `nil`, all found by the compiler. Not found by it: `==` now compares pointers, and `json:",omitempty"` drops the field of a live row where gorm wrote `null`. |
| `optimisticlock.Version` field (`gorm.io/plugin/optimisticlock`), or any type with `UpdateClauses`/`CreateClauses` | A schema error. Declare it `int64` and write the check: `read := v.Version; v.Version++; err := repo.Where("version = ?", read).Update(ctx, &v)`; `ErrNoRows` means someone was first (gorm: `RowsAffected == 0`). New rows start at 1: set it. Name `"version"` in an `Updates`. `softDelete:false` in the tag makes the type an ordinary column, **without** the check. |
| Pluralized table names by default | Opt-in: `orm.UseNamingStrategy(orm.GormNaming)` gives gorm's exact table and column names globally. Otherwise `snake_case(TypeName)` singular, or pin with `TableName()`. (`orm.UseNamingStrategy(orm.NativePluralNaming)` pluralizes native snake_case — not gorm-exact for acronyms.) |
| Existing gorm database whose table name now differs (new `TableName()`, or not using `GormNaming`) | Declare gorm's name so `AutoMigrate` renames that table instead of creating an empty one: `func (User) PreviousTableNames() []string { return []string{"users"} }`, or `orm.AutoMigrate[User](ctx, db, orm.WithPreviousTableNames("users"))`. An empty new table left by an earlier run is dropped first; a new table with rows → error, never a merge. |
| Every tag token is an option (`primaryKey;autoIncrement`) | In `orm:"..."` the first token is the column name: `orm:"id,pk,autoincrement"` or `orm:",pk,autoincrement"`. `orm:"pk,autoincrement"` / `orm:"type:text"` fail with a did-you-mean error before any DDL. A column named like an option: `orm:"column:index"`. |
| Shared `index:<name>` / `uniqueIndex:<name>` = one composite index | Same: one composite index, ordered by `priority:` then field order. Unsupported index sub-options are a schema error, never part of the name. |
| Index names `idx_<table>_<col>` | Under `GormNaming`, the same `idx_<table>_<col>` (hash-shortened past 64 characters, on Postgres past 63, as gorm). Under the default naming `ix_`/`ux_<table>_<col>`, but `AutoMigrate` matches live indexes by definition (columns, order, direction, uniqueness, predicate; on Postgres also the NULL order), so gorm's indexes — and the index behind a gorm `unique` constraint — are adopted, not duplicated. |
| `uniqueIndex` / `unique` is a full unique index; a soft-deleted row keeps its value | On a `soft_delete` model it is partial (`WHERE deleted_at IS NULL`; functional on MySQL 8.0.13+), so a soft-deleted value is reusable — except on MariaDB / older MySQL, where it is a plain full unique index, as in gorm, and a soft-deleted row's value can't be reused. To keep the full one (e.g. deleted rows are restored), add `includeDeleted`: `gorm:"uniqueIndex:n,includeDeleted"` (unnamed `uniqueIndex:,includeDeleted`) or `uniqueindex:n:includedeleted` in an orm tag, which the porter writes; gorm's index then matches the model. Without it an upgraded gorm database keeps gorm's full index until converged: `AutoMigrate` logs a warning and `orm.Diff` reports it in `ChangedIndexes`. `orm.WithReplaceChangedIndexes()` replaces it (a `unique` constraint too, except on SQLite, which needs a table rebuild); `orm.GenerateMigration` emits the SQL to review. |
| A unique index on SQL Server accepts one NULL | A nullable column's unique index is filtered (`WHERE col IS NOT NULL`) and accepts any number; gorm's plain one is a changed index. Tag a unique column that a foreign key references `not null`. |
| A Postgres index on a nullable column sorts NULLs last | The model's is `NULLS FIRST` (not on a `not null` column, whose gorm index matches), so typed `query.Asc`/`Desc` can read it; gorm's one (`idx_<t>_deleted_at` included) is a changed index: one `Info` line each at every start (harmless; typed ordering on that column may sort instead of reading the index) until `orm.WithReplaceChangedIndexes()` rebuilds it. |
| Postgres `type:timestamp` columns with `TimeZone=…` in the DSN: gorm reads them in that zone | LiteORM stores and reads a `TIMESTAMP` as UTC, whatever zone the `time.Time` has, unless `postgres.Open` gets `postgres.WithTimestampLocation(loc)`. Rows gorm wrote with `time.Now()` on a server not in UTC hold local time, also without `TimeZone=…`: name that zone, or convert them (`at AT TIME ZONE 'Europe/Berlin' AT TIME ZONE 'UTC'`); keep `TimeZone` in the DSN for the server's `now()`. A time type whose `Scan` takes a UTC time for local time (search for `time.Local` in `Scan` methods) needs `postgres.WithTimestampLocation(time.Local)`, or new rows silently read back shifted and filters on a time miss old rows. `timestamptz`, gorm's default, needs nothing |
| SQLite: times are text in the server's zone (`2024-07-01 12:00:00-04:00` from the mattn, glebarez and libtnb drivers; `2024-07-01T12:00:00-04:00` from `gormlite`) | Times are bound in UTC (`2024-07-01 16:00:00 +0000 UTC`) and compared as text: old rows read correctly, but `expires_at <= ?`, `=` and `ORDER BY` over them are **silently wrong**. Before the first write, either convert once (open with `file:app.db?_time_format=sqlite` for good, read each row and write its times back with `query.Update`) or open with `file:app.db?_timezone=Local&_time_format=sqlite` (both parameters; not for `gormlite`), which keeps gorm's behaviour as long as the zone doesn't change. The zone holds for every time in the database, also one the program converted with `.UTC()`, and zone-less text (`CURRENT_TIMESTAMP`) is read in it. Without `_time_format=sqlite` the mattn driver reads LiteORM's times as the zero time, so there is no going back to the gorm build. |
| SQLite DSN `app.db?_pragma=…` or `app.db?busy_timeout=…` | `sqlite.Open` refuses parameters behind a plain path and names the URI to use: `file:app.db?_busy_timeout=…&_journal_mode=…` (an unknown name is an error). |
| SQLite journal mode untouched | `sqlite.Open` switches the file to WAL for good. Keep it with `file:app.db?_journal_mode=DELETE`, or whatever the file has with `?_pragma=journal_mode`. |
| NULL into a plain `string`/`int`/`time.Time` field reads as the zero value | An error. Every column gorm's `AutoMigrate` added later is NULL in the older rows, so an existing gorm database needs `liteorm.WithNullAsZero(true)` at `Open` (or pointer fields); a fresh test database doesn't show it. A full `Update`/`Save` writes the zero back, also to a `default:null` column (the second `""` breaks a unique index): name the columns with `Updates`, write NULL with `ToNull()`. A zero foreign key loads no relation, as in gorm. |
| `gorm.Model`'s `DeletedAt` carries `index` | `soft_delete` implies the same index; gorm's `idx_<t>_deleted_at` is adopted (see the Postgres NULL order above). A soft-delete table without one gets it on the next `AutoMigrate` (an index build at startup on large tables). |
| A soft delete writes only `DeletedAt` | `Delete` and `Restore` also stamp the `autoupdatetime` fields, so `UpdatedAt` of a deleted row is the time of the delete. |
| Hooks as methods, `BeforeCreate(tx *gorm.DB) error` (a logged warning if mis-signed) | Also methods, also a logged warning if mis-signed (gorm's signature included), with a new signature: `func (u *User) BeforeCreate(ctx context.Context, ev *orm.Event[User]) error`. Pin each one so a wrong signature fails the build: `var _ orm.BeforeCreateHook[User] = (*User)(nil)` (see orm-models skill). |
| An error of an `After*` hook undoes the write (gorm's own transaction) | The error is returned, the row stays. Wrap the write in `liteorm.Transaction` where such a hook can fail. |
| `tx.Statement.SetColumn("updated_by", …)`, or a field set, in `BeforeUpdate` | Set the field. `Update` and `Save` store it; `Updates(ctx, &u, "name")` stores only the columns it names, so name `"updated_by"` too. |

## Pitfalls

- Replace an embedded `gorm.Model` with a `type Model struct` of your own that keeps `ID uint`, once per package; the porter's note has it in full. Code that uses `x.ID` or `Model: gorm.Model{ID: 1}` then needs at most the `gorm.` removed. Switching the key to `int64` breaks every place that passes it on.
- After porting, accessing a relation field without `orm.Load` returns zero — there is no lazy fetch to fall back on.
- Upgrading an existing gorm database: if a model's table name changed in the port, `AutoMigrate` creates an empty table beside gorm's unless you declare the old name (`PreviousTableNames()` / `WithPreviousTableNames`). Before the first upgrade run, compare each model's `Table` (from `orm.SchemaOf[T]()`) with the live names from `orm.IntrospectTables`.
- `orm.UseNamingStrategy` has to run before any model is used, `AutoMigrate` included; with several entry points (server, command, tests) put it in an `init` of the models' package.
- The rewritten `*time.Time` field needs the `time` import; run `goimports`.
- Hand-writing `orm:"pk"` (gorm habit) is an error, not a column named `pk` — put the column name (or nothing) first: `orm:",pk"`.
- Under the default strategy, an untagged field of a gorm model is named natively even when its neighbours carry gorm tags (`APIKey string` → `apikey`, not gorm's `api_key`). Use `GormNaming`, name the column, or run the porter; otherwise `AutoMigrate` against gorm's table errors rather than adding the column.
- After the first `AutoMigrate` on an upgraded gorm database, run `orm.Diff` once: `ChangedIndexes` lists the gorm unique indexes that still differ from a fresh liteorm database (full vs partial under soft delete), and `RemovedIndexes` the gorm indexes no model index matches (e.g. per-column uniques replaced by a composite one). Converge the changed ones with `orm.WithReplaceChangedIndexes()` or `orm.GenerateMigration`, not with a hand-written list of `DROP INDEX`: gorm's index satisfies the model while `AutoMigrateAll` runs, so a migration that drops it afterwards leaves the table with neither index until `AutoMigrateAll` runs again (if you must drop by hand, call it again when the runner's `Up` returns `n > 0`). Otherwise upgraded and fresh databases will disagree on whether a soft-deleted value can be reused.

## Deeper

- See the orm-models and codegen skills.
- API: https://pkg.go.dev/liteorm.org/orm and https://pkg.go.dev/liteorm.org/gen
