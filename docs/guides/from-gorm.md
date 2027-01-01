# Coming from gorm

LiteORM's `orm` front-end is deliberately close to gorm in spirit — declarative models, struct tags, associations, hooks, soft delete — so most of what you know transfers. It even **reads `gorm:"..."` tags natively**, so a model carried over keeps its tags as they are. What a model needs to read a database gorm created is its names: table names, and the column names of untagged fields with runs of capitals such as `TLSMode`, follow LiteORM's naming strategy, which differs from gorm's. Call `orm.UseNamingStrategy(orm.GormNaming)` once at startup, or give each model a `TableName()` — see [Names: opening a gorm database](#names-opening-a-gorm-database). The differences are intentional: they trade a little magic for predictability (no lazy loading, no silent pluralization, errors instead of silent no-ops). This guide maps the API and calls out what changes.

## Verb mapping

| gorm | LiteORM |
| --- | --- |
| `db.Create(&u)` | `repo.Create(ctx, &u)` |
| `db.Save(&u)` | `repo.Save(ctx, &u)`; for a new row whose key several callers may save at once, [`Upsert`](crud.md#save-upsert-and-find-or-create), since only one of the `Save`s inserts it and the others get `ErrUnique`, where gorm's insert updates on a conflict |
| `db.First(&u, id)` / `Take` | `repo.Get(ctx, id)` (→ `ErrNoRows`) |
| `db.Find(&us)` | `repo.Find(ctx)` (scoped) · or `query.Select[T](db).All(ctx)` |
| `db.Where("age > ?", n)` | `.Where("age > ?", n)` (raw) · or `.Filter(query.Col[int]("age").Gt(n))` (typed) |
| `db.Where("id IN ?", ids)` | `.Where("id IN ?", ids)` · or `.Filter(query.Col[int64]("id").In(ids...))` (typed) |
| `db.Where(&User{Admin: true})` | `.Filter(query.Col[bool]("admin").Eq(true))`: there is no [struct condition](#whats-different-and-why) |
| `db.Where("a = ?", x).Or("b > ?", y)` | `.Where("a = ? OR b > ?", x, y)` · or `.Filter(query.Or(query.Col[string]("a").Eq(x), query.RawPredicate("b > ?", y)))` |
| `cond := db.Where("data ->> 'sub' = ?", id)`, then `db.Where(cond).Find(&rows)` and `db.Model(&T{}).Where(cond).Updates(…)` | `cond := query.RawPredicate("data ->> 'sub' = ?", id)`, then `.Filter(cond)` on the select and on the update |
| `db.Where("email", v)` | `.Where("email = ?", v)`: a condition is written in full, and a column name alone reaches the database as it is |
| `db.First(&u)` where `u.ID` is set | `repo.Get(ctx, u.ID)`: gorm adds the key of the struct as a condition, LiteORM reads nothing from a destination |
| `db.Limit(1).Find(&u)`, no error when there is none | `repo.Limit(1).Find(ctx)` and `len`, or `First` and `errors.Is(err, liteorm.ErrNoRows)` |
| `db.Select("id", "name").First(&u)` | `query.Select[User](db).Project("id", "name").First(ctx)` |
| `db.Table("user_groups").Where(…).Scan(&rows)` | `query.Raw[Row](ctx, db, …)`, or a struct for the table with a `TableName()` |
| `db.Table("events_2024").Where(…).Update("sent", true)` or `.Delete(&Event{})` | `query.Update[Event](db).Table("events_2024")` or `query.Delete[Event](db).Table("events_2024")` with `Filter` and `Exec`; `query.Select[Event](db).From("events_2024")` to read. `query` has no soft delete: set the column of a [soft-delete model](soft-delete.md) with `Update` |
| `db.Pluck("email", &out)` | `query.Pluck(ctx, query.Select[User](db), query.Col[string]("email"))` |
| `db.Model(&u).Update("name", v)` | `u.Name = v`, then `repo.UpdateOnly(ctx, &u, "name", "updated_at")`: [`updated_at` is written only when named](#whats-different-and-why) |
| `db.Updates(values)` | `repo.Update(ctx, &v)` · partial: `repo.UpdateOnly(ctx, &v, "col", ...)` |
| `db.Model(&User{}).Where("1 = 1").Update("nick", nil)` | `query.Update[User](db).Set(query.Col[*string]("nick").ToNull()).Where("1 = 1").Exec(ctx)` |
| `db.Where("tenant = ?", t).Save(&u)`, `….Updates(&u)`, `….Delete(&u)` | `repo.Where("tenant = ?", t).Save(ctx, &u)`, `Update`, `Delete`: the condition is [added to the key](scopes.md#writes-stay-in-the-view), as in gorm, and no match is `liteorm.ErrNoRows`. [`Save` differs](#whats-different-and-why) |
| `db.Delete(&u)` | `repo.Delete(ctx, &u)` (soft when the model has a `softdelete` column) |
| `db.Where("order_id = ?", id).Delete(&Item{})` | `orm.NewRepo[Item](db).Where("order_id = ?", id).DeleteMatching(ctx)`, a soft delete on a soft-delete model; with `Unscoped()`, `query.Delete[Item](db).Where("order_id = ?", id).Exec(ctx)` |
| `db.Unscoped().Delete(&u)` | `repo.ForceDelete(ctx, &u)` |
| `db.Unscoped().Find(&us)` | `repo.IncludeDeleted().Find(ctx)` |
| `db.Clauses(clause.Returning{}).Where("used = ?", false).Delete(&tokens)` | `query.Delete[Token](db).Where("used = ?", false).Returning(ctx)`, which gives the rows; `query.Update` has it too |
| `db.Clauses(clause.Locking{Strength: "UPDATE"})` | `.ForUpdate()` of the `query` builder, or `.ForNoKeyUpdate()`, `.ForShare()` or `.ForKeyShare()`; on SQLite an error, or left out as gorm does when you open it with [`liteorm.WithOptionalRowLocks(true)`](concurrency.md#code-that-also-runs-on-sqlite). `Exists` locks the row it finds; [`Count` refuses a lock](concurrency.md#locks-with-exists-and-count) |
| (un-delete by hand) | `repo.Restore(ctx, &u)` |
| `db.FirstOrCreate` / `FirstOrInit` | `repo.FirstOrCreate(ctx, &v, conds...)` / `repo.FirstOrInit(ctx, &v, conds...)` |
| `db.Where(cond).Assign(values).FirstOrCreate(&v)` | `repo.Upsert(ctx, &v, query.OnConflict("col").DoUpdate("a"))` when `cond` is a unique key; otherwise `FirstOrCreate` and `UpdateOnly` in a transaction |
| `clause.OnConflict{...}` upsert | `repo.Upsert(ctx, &v, query.OnConflict("col").DoUpdate("a", "b"))`; of a slice, `repo.UpsertMany(ctx, vs, n, oc)`, which reads no keys back. Leave a `Where` beside it out: gorm ignores it, and LiteORM [refuses it](scopes.md#writes-stay-in-the-view) |
| `db.Exec("INSERT INTO works (…) SELECT … FROM networks ON CONFLICT DO NOTHING")` | `query.InsertFrom[Work](db, query.Select[Network](db)).Set(kind.To("network"), resourceID.ToRaw("?", id)).OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).Exec(ctx)`, see [INSERT … SELECT](query-writing.md#insert--select) |
| `res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&v)`, then `res.RowsAffected == 1` | `created, err := repo.CreateIfAbsent(ctx, &v, "user_id", "client_id")`, right on [every backend](crud.md#save-upsert-and-find-or-create). When nobody asks, `repo.Upsert(ctx, &v, query.OnConflict("url").DoNothing())`. For a slice, `stored, err := repo.CreateManyIfAbsent(ctx, vs, 100, "url")` returns the count |
| `clause.OnConflict{..., Where: clause.Where{Exprs: ...}}` | `query.OnConflict("k").DoUpdate("a").Filter(at.Lt(cutoff))`, with typed columns of the existing row. A row that doesn't meet it is `liteorm.ErrNoRows` instead of `RowsAffected == 0`. On MySQL, where gorm drops the condition and updates the row, it is an error |
| `clause.OnConflict{UpdateAll: true}` | `repo.Upsert(ctx, &v, query.OnConflict("id"))`: every column but the key and the `autoCreateTime` ones, as in gorm, which also leaves out those with a default the database computes |
| `clause.OnConflict{DoUpdates: clause.Assignments(map[string]any{"n": gorm.Expr("t.n + EXCLUDED.n")})}` | `n := query.Col[int64]("n")`, then `query.OnConflict("col").Set(n.ToRaw("? + ?", n, n.Proposed()))`, one form for every backend |
| `db.Omit(clause.Associations).Save(&u)` / `Omit("Posts")` on an update | `repo.Update(ctx, &u)`: an update never writes a relation. An insert of a struct with a filled relation takes `repo.Omit("Posts").Create(ctx, &u)` |
| `db.Preload("Posts").Preload("Profile").First(&u, id)` | `u, err := orm.NewRepo[User](db).Preload("Posts").Preload("Profile").Get(ctx, id)`: one query for each relation, N+1-safe |
| `db.Preload("Posts", func(db *gorm.DB) *gorm.DB { return db.Order("rank") })` | `repo.Preload("Posts", orm.LoadOrderBy(query.Asc(query.Col[int]("rank"))))` |
| `db.Preload("A", byRank).Preload("A.B", byRank)` | `byRank := orm.LoadOrderBy(query.Asc(query.Col[int]("rank")))`, then `repo.Preload("A", byRank).Preload("A.B", byRank)` |
| `Preload` on a query with joins, or for rows read before | `orm.NewPreloader[User](db).With("Posts").With("A.B").Load(ctx, users)`, `LoadOne(ctx, &u)` for one row, or `orm.Load[User, Post](ctx, db, users, "Posts")` for one relation |
| `db.Model(&u).Association("Posts").Append(...)` | `rel, err := orm.AssociationOf[User, Post](db, &u, "Posts")` → `rel.Attach`/`Replace`/`Detach`/`Clear`/`Count` |
| `db.AutoMigrate(&A{}, &B{})` | `orm.AutoMigrateAll(ctx, db, []any{A{}, B{}})`, options after the models |
| `gormigrate.New(db, opts, migrations).Migrate()` | `migrate.NewGoMigrator(db, migrate.WithHistoryTable("migrations", "id")).Up(ctx, migrations)`, on the same history: [taking over from gormigrate](migrations.md#taking-over-from-gormigrate) |
| `db.Migrator().HasTable(&User{})` / `HasColumn` | `orm.IntrospectTables(ctx, db)` lists the tables, `orm.IntrospectColumnTypes(ctx, db, "users")` a table's columns, none when there is no such table |
| `HasIndex` / `HasConstraint` | `orm.IntrospectIndexes(ctx, db, "users")` lists a table's indexes, `orm.IntrospectAllForeignKeys(ctx, db)` the foreign keys of all tables, with their columns, actions and names (`""` on SQLite, whose catalog has none) |
| `RenameTable`, `RenameIndex`, `DropIndex`, `DropConstraint`, `CreateView` and the like | the database's own statement through `db.Exec`; for a table, [`PreviousTableNames`](migrations.md#renaming-a-models-table) |
| `sqlDB, _ := db.DB(); sqlDB.Ping()` | `db.Ping(ctx)` |
| `db.Scopes(fn)` | `repo.Scopes(fn)` |
| `db.Count(&n)` | `repo.Count(ctx)` |
| `db.Limit(-1)` / `db.Offset(-1)`, no limit | don't call `.Limit` / `.Offset`: a negative one is an error, and `Limit(0)` returns no rows |
| `db.Transaction(func(tx) { ... })` | `liteorm.Transaction(ctx, db, func(tx) error { ... })` (auto commit/rollback; `TransactionRetry` adds retry-on-contention) |
| `db.Transaction(fn, &sql.TxOptions{Isolation: sql.LevelSerializable})` | `liteorm.Transaction(ctx, db, fn, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable})` |
| `func F(db *gorm.DB)`, called with a database or a transaction | `func F(ctx context.Context, db liteorm.Session)`, or `liteorm.Transactor` when `F` begins a transaction itself |
| `tx.Transaction(fn)` in a transaction | `liteorm.Transaction(ctx, tx, fn)`: a savepoint, as in gorm; options there are an error, which gorm ignores |
| `lib.Do(tx.Statement.ConnPool.(*sql.Tx))`, a library in the same transaction | `sqlTx, ok := mysql.SQLTx(tx)`, `postgres.Tx(tx)` for a `pgx.Tx`; see [one transaction with other code](transactions.md#one-transaction-with-other-code) |
| `db.Raw(sql).Scan(&out)` | `query.Raw[T](ctx, db, sql, args...)` |
| `db.Raw("… ?", v).Scan(&out)` / `db.Exec("… ?", v)` | `query.RawWithMarkers[T](ctx, db, "… ?", v)` / `query.ExecWithMarkers(ctx, db, "… ?", v)`: `?` on every backend, where `query.Raw` and `db.Exec` take the placeholders of the database, `$1` on Postgres |
| `gorm.Config{NowFunc: now}` / `db.NowFunc()` | `liteorm.WithClock(now)` in `Open` / `db.Now()` (without a clock gorm uses local time, LiteORM UTC) |
| `gorm:"serializer:json"` field | works as-is, a struct or slice-of-struct field included, or `orm:"col,codec:json"` (what the porter writes); on a primary key too, whose foreign keys then need the same serializer — see [field codecs](field-codecs.md) |
| `gorm:"-:migration"` field | works as-is, or `orm:"col,nomigrate"`: read and written, never created by `AutoMigrate` |
| `gorm:"->"`, `gorm:"<-:create"`, `gorm:"<-:update"` permissions | work as-is: read-only, written on create only, written on update only; `orm:"col,readonly"` / `orm:"col,writeonly"` are the read-only and write-only forms |

## What's different (and why)

- **Table names are singular by default.** Out of the box `User` maps to table `user`, not `users`. To open a database gorm created, either switch to gorm's names with `orm.UseNamingStrategy(orm.GormNaming)` or pin each table with `func (User) TableName() string { return "users" }` — see [names: opening a gorm database](#names-opening-a-gorm-database).
- **A changed table name keeps its data only when you declare the old one.** If a ported model ends up with a different table name than gorm gave it (a new `TableName()`, or a naming strategy other than gorm's), `AutoMigrate` would create an empty table next to the gorm one. Declare gorm's name and the existing table is renamed instead, rows, ids and foreign keys included: `func (User) PreviousTableNames() []string { return []string{"users"} }`, or `orm.AutoMigrate[User](ctx, db, orm.WithPreviousTableNames("users"))`. If a build already ran without the declaration and left an empty table under the new name, that empty table is dropped first; if the new table already holds rows it is an error, never a merge — see [Renaming a model's table](migrations.md#renaming-a-models-table).
- **`gorm:"..."` tags are read as-is.** A gorm-tagged model keeps its column names; you don't have to convert tags to `orm:"..."`. Each value means what it means to gorm: a flag is set by a bare key or any value but an empty one and `false`, so `autoCreateTime:0` stamps and `primaryKey:` is no key, where an `orm` tag reads `0`, `off` and `no` as off; see [how gorm tags are read](#how-gorm-tags-are-read). The field types can stay too, a `gorm.DeletedAt` among them: it makes the model a [soft-delete](soft-delete.md) one by its type alone, in an embedded `gorm.Model` as well. When you drop the gorm dependency it becomes a `*time.Time` tagged `softdelete`, which the porter below does for you.
- **In an `orm:"..."` tag the first token is the column name.** gorm's `gorm:"primaryKey;autoIncrement"` is all options; the `orm` equivalent is `orm:"id,pk,autoincrement"` (or `orm:",pk,autoincrement"` to keep the default name). A tag that starts with an option, such as `orm:"pk,autoincrement"` or `orm:"type:text"`, is rejected with a did-you-mean error before any SQL runs. For a column genuinely named like an option, write `orm:"column:index"` — see [the tag grammar](declaring-models.md#the-tag-grammar).
- **Relations join on the columns gorm joins on**, also when a has-one and a belongs-to are both possible, for every relation field with a `gorm:` tag and all of them under `orm.GormNaming`; see [relations read as gorm reads them](associations.md#relations-read-as-gorm-reads-them). An untagged relation field under LiteORM's native naming follows [its own order](conventions.md#foreign-key-naming), which prefers the belongs-to. Three things stay different: LiteORM joins on one column, so a `foreignKey:A,B` is an error; where several rows match a has-one it takes the first the database returns, where gorm keeps the last; and both keys must hold the same kind of value, so an `OwnerID string` that refers to a `uint` key, which gorm converts, is an error.
- **A join table is its two keys.** LiteORM has no `SetupJoinTable`, so a many-to-many knows nothing of the table's other columns. An `Attach` writes the keys only: a further column gets its default or NULL, a `CreatedAt` among them, and one that is `NOT NULL` without a default makes the call an error. A soft-delete column of the join table isn't looked at either, so a load gives, and `Count` counts, targets whose link is marked deleted, which gorm leaves out. Model such a table as its own entity: a `Membership` with `UserID`, `GroupID`, its other columns and a belongs-to on each side, a `Memberships []Membership` on both models instead of the many-to-many, `Preload("Memberships.Group")` to read them, and `Create` and `Delete` of a `Membership` to link and unlink.
- **`First` and `FirstOrCreate` have no order of their own.** gorm's take the row with the lowest key. LiteORM's give any row that matches, and which one can change with an index. When the condition can match several rows, name the order: `repo.Where("status = ?", s).OrderBy(query.Asc(query.Col[int64]("id"))).First(ctx)`.
- **Eager loading is explicit and N+1-safe.** There's no lazy loading; you name exactly the relations you want, with `Preload` on the repository or `orm.Load`/`LoadPath` on rows you have, and each is one batched query (the test suite asserts the query count). Touching an unloaded relation field gives the zero value, never a hidden query. The condition or order of a nested preload applies to the last level of its path, as in gorm; see [ordering each level](associations.md#ordering-each-level).
- **Reads return values.** `Get` returns a `T` and `Find` a `[]T`; there is no destination to pass and no `[]*T`. Where the program works with pointers, take the address of an element, `&users[i]`. `Get` of a missing row is `ErrNoRows`, not an empty struct. A list without rows is an empty slice, `[]` in JSON, as in gorm.
- **Hooks have another signature.** `BeforeCreate(tx *gorm.DB) error` becomes `BeforeCreate(ctx context.Context, ev *orm.Event[User]) error`. One on a base struct runs for the models that embed it, as in gorm, with the event of the base: `func (b *Base) BeforeCreate(ctx context.Context, ev *orm.Event[Base]) error`; see [hooks of an embedded struct](hooks.md#hooks-of-an-embedded-struct). A method left with gorm's signature never runs, and is [logged](hooks.md#a-method-that-never-runs) at `Warn` once for each model. gorm does the same with LiteORM's while both share a model.
- **An error of an `After` hook leaves the row.** gorm runs every write with its hooks in a transaction, so an error of `AfterCreate`, `AfterUpdate`, `AfterSave` or `AfterDelete` undoes the write. LiteORM returns the error, but the row stays as written, unless the write runs in a transaction that you roll back. Wrap the write in [`liteorm.Transaction`](transactions.md) where such a hook can fail.
- **A hook doesn't add columns to an `Updates`.** `u.UpdatedBy = …` in `BeforeUpdate` is stored by `Update` and `Save`, which write the whole row, but not by `repo.UpdateOnly(ctx, &u, "name")`, where gorm's `tx.Statement.SetColumn` adds the column. Name it too: `repo.UpdateOnly(ctx, &u, "name", "updated_by")`.
- **A `query` builder is changed by the methods called on it.** A builder that was filtered for one read keeps the filter for the next; build each [from a function](query-reading.md#one-builder-several-queries). The views of a repository are copies.
- **A condition names its columns.** gorm turns `Where(&User{Admin: true})` into a filter on the fields that are set, and silently leaves out one that is `false`, `0` or `""`. LiteORM has no condition by struct or map. Write a typed predicate for each column, in which a zero value counts like any other: `Filter(query.Col[bool]("admin").Eq(false))`. For filters that are optional, collect the ones you need in a `[]query.Predicate` and pass it as `Filter(preds...)`; an empty one matches every row.
- **Keyed `Update`/`Delete` return `ErrNoRows` on no match.** Updating a row that is missing, soft-deleted or left out by the view's conditions is `liteorm.ErrNoRows`, not a silent success — so a no-op is something you can detect. (gorm reports `RowsAffected` instead.) Reach a soft-deleted row on purpose with `IncludeDeleted()`.
- **`Preload` leaves out soft-deleted related rows** unless it has `orm.LoadIncludeDeleted()`, also when the repository view is `IncludeDeleted()`. gorm's `Unscoped()` reaches the related rows too. A row lock of the view doesn't reach them either.
- **`AfterFind` runs for related rows** as in gorm: once per row read, after the row's own relations. With `Preload` the row that was asked for comes last, as in gorm. The hooks of rows you pass to `Load` or a `Preloader` ran when they were read, before their relations were there.
- **Deleting by condition runs no hooks.** `repo.Where(…).DeleteMatching(ctx)` sets `deleted_at` on a soft-delete model, as gorm's `Where(…).Delete(&Item{})` does, but calls no `BeforeDelete` or `AfterDelete`, which gorm calls once with the struct you pass. `query.Delete` is gorm's `Unscoped()` delete: the rows are gone for good.
- **`NOT IN` an empty list matches every row.** A slice after `IN ?` or `IN (?)` is [written out](query-raw.md#a-list-after-in) as in gorm, and `IN` an empty one matches nothing in both. gorm writes the empty list as `(NULL)`, so there `NOT IN` matches nothing either; in LiteORM it matches every row, as excluding nothing should. Look for code that relies on the first. gorm also writes out a slice bound to any other `?`; LiteORM binds it there as one value, an array on Postgres and an error on the other backends.
- **Raw SQL takes no named arguments.** gorm replaces `@name` with the value of a `sql.Named`, a map or a struct field. In LiteORM a raw condition, `RawWithMarkers` and `ExecWithMarkers` take one `?` for each argument in order: `Where("name1 = @name OR name2 = @name", sql.Named("name", n))` becomes `Where("name1 = ? OR name2 = ?", n, n)`. A `sql.Named` reaches the driver as it is, so `@name` works on a backend whose driver knows it and fails on the others, on Postgres with an error about a column `name`; a map fails on all of them. A typed predicate (`Filter`) needs no markers.
- **No cascade saves.** A write persists one model; you save associations explicitly (create the rows, then wire them with `orm.AssociationOf`). Where gorm's `Create` would also insert the rows in a has-many, has-one or many-to-many field, or the struct of a belongs-to whose key is zero, LiteORM's returns an error that names the field, so a ported call never drops them silently. Call `CreateWithRelations` instead, or create those rows yourself and name the field in `Omit("Items")`, as in gorm; see [writing associations](associations.md#writing-associations). `CreateWithRelations` differs from gorm's `Create` where that can hide a mistake:
  - A has-many or has-one child whose key is taken is `liteorm.ErrUnique`. gorm moves the child to the new owner.
  - A many-to-many target with a set key must exist, and is only linked. gorm inserts it when it is missing, and links a wrong or zero key when a unique value of it is taken.
  - A belongs-to is not followed: create that row first and set the foreign key. gorm inserts it when it is missing.
  - `Omit("Tags.*")`, gorm's "link, don't write", isn't needed: a target with a key is never written. A dotted name in `Omit` is an error.
  - `AfterCreate` and `AfterSave` run before the row's children exist.
  - Structs from a transaction that was rolled back keep their keys, so build them anew for a retry.
- **A zero value takes its `default:`, as in gorm.** On a field with a gorm tag, an insert stores the default for `false`, `0` or `""` and the field gets the stored value; `default:null` stores NULL. Use a pointer to store a zero value, or add LiteORM's `omitzero:false` to the tag. The default of a boolean field may be spelled as in gorm, `default:true` or `default:1`, on every backend. Two differences from gorm: an automatically stamped time is stamped rather than left to its default, and MySQL returns a default the server computes to `Create` too. An `orm:"..."` tag has to ask for this with `omitzero`, which the porter writes. See [zero values and defaults](declaring-models.md#zero-values-and-defaults).
- **A key that is set is written, when the model has gorm tags.** An insert stores `ID: 5` as 5 and has the database assign a zero key, as in gorm. That takes a gorm tag on the key, or on any other column when the key has no tag. In a model without a single gorm-tagged column the database assigns the key whatever the field holds, so give the key a `gorm:"primaryKey"` tag (or `orm:"id,omitzero"`, which the porter writes) if seeds, imports or tests set keys. An `Only` that doesn't name the key still writes it; `Omit` it to have one assigned. On Postgres set keys don't advance the sequence, in gorm either: see [setting the key of a new row](conventions.md#setting-the-key-of-a-new-row).
- **`Save` doesn't revive a soft-deleted row.** As in gorm, it inserts a row whose set key does not exist yet. Where gorm overwrites a soft-deleted row with that key, `deleted_at` included, LiteORM returns `ErrNoRows`; call `Restore` first.
- **`Save` keeps to its conditions.** When gorm's `db.Where("tenant = ?", t).Save(&u)` updates no row, it goes on to an `INSERT … ON CONFLICT DO UPDATE` that has no condition, so the row of another tenant, or one with a newer version, is overwritten after all. LiteORM returns `ErrNoRows` and writes nothing. To overwrite the row whatever it holds, leave the condition out. To notice a conflict, test for `ErrNoRows` where the gorm code looked at `RowsAffected`.
- **A `NULL` in a plain field is an error, unless you ask for gorm's zero value.** gorm reads a `NULL` into a `string`, `int` or `time.Time` field as its zero value; LiteORM refuses it. A database gorm migrated often has such rows: `AutoMigrate` adds a new field's column as nullable unless it has `not null` and a default, so every row older than the field holds `NULL` there, and a test on a fresh database never shows it. Open the database with [`liteorm.WithNullAsZero`](../reference/configuration.md#withnullaszero) to read them as gorm does, and as in gorm a zero foreign key then loads no relation and a full update writes the zero value back, a `default:null` field's included; or make the field a pointer where the difference matters. A single column read with `Pluck` is an error in both. gorm doesn't call the `Scan` method of a type of your own for a `NULL`; LiteORM does, as `database/sql` does, so a `Scan` that only takes bytes or text returns its error there. With `WithNullAsZero` such a field is set to its zero value; without it, let `Scan` accept nil.
- **Setting a column to `NULL` takes a field that can hold it.** `ToNull()` works for a pointer or a `sql.Null` field. For a plain one, whose column gorm would set, it works when the database is opened with `WithNullAsZero` or the field is tagged `default:null`, and is refused otherwise and for a `not null` column. Make the field a pointer, or, for a one-off cleanup, assign `ToRaw("NULL")`.
- **On MySQL and MariaDB a batch leaves the generated keys at zero.** `Create` sets the key of its row on every backend, `CreateMany` only where the server returns the rows it wrote. MySQL and MariaDB report just the first key of a statement. gorm counts up from it, which the servers don't promise under every `innodb_autoinc_lock_mode`, MySQL's default included; LiteORM doesn't guess. When you need the keys, call `Create` for each row in a transaction, or set the keys yourself.
- **Times in SQLite are stored in UTC.** gorm's SQLite drivers store the server's local time as text, so comparing old rows with a bound time in SQL goes wrong without an error. [Times in a SQLite database](#times-in-a-sqlite-database) has the two ways out.
- **A SQLite DSN with parameters starts with `file:`.** gorm's drivers open `app.db` for `app.db?_pragma=busy_timeout(5000)`, and set or ignore what follows the `?`. `sqlite.Open` takes parameters in a `file:` URI only: a plain path with some is an error that gives the URI to use. There a pragma has an underscore, `_busy_timeout=5000`, or the form `_pragma=busy_timeout(5000)`, and a name the driver doesn't know is an error; see [connecting](connecting.md#sqlite).
- **`sqlite.Open` switches a database file to WAL.** gorm's SQLite drivers leave the journal mode as it is. The switch lasts: the file stays in WAL for every program that opens it later, and a backup has to include the `-wal` file beside it, or use SQLite's own backup. To keep the rollback journal, gorm's default, open `file:app.db?_journal_mode=DELETE`; to keep whatever mode the file has, `file:app.db?_pragma=journal_mode`, which only asks for it. See [tuning SQLite](performance.md#sqlite-pragma-and-wal-tuning).
- **`sqlite.Open` enforces foreign keys, and waits for a lock.** gorm's SQLite drivers leave `foreign_keys` off, so the constraints gorm wrote were never checked and the file may hold rows that break them; a write that sets the key of such a row, a full `Update` included, then fails. Add `_pragma=foreign_keys(0)` to the DSN to go on as before, or list the rows with `PRAGMA foreign_key_check` and repair them. It also sets a `busy_timeout` of five seconds: a write that meets another one waits, where it could fail with `database is locked`.
- **Logging goes through `log/slog`, and is quiet by default.** gorm prints failed and slow statements to the console, values included. LiteORM writes every statement at `Debug` to the logger you pass with `liteorm.WithLogger`, so at the usual level nothing shows, not even a failed one: you get its error. What does show is `AutoMigrate`'s notes on indexes it left as they are, at `Info` and `Warn`; without `WithLogger` they go to `slog.Default()`, which writes to standard error. To log failures and slow statements only, register an [observer](observability.md), which sees each statement's error and duration whatever the log level. For another logging library, pass a `slog.Logger` over its `slog.Handler`. `liteorm.WithLogArgs(false)` keeps the values out of the [statement log](logging.md).
- **Context first.** `ctx` is the first argument everywhere, instead of `db.WithContext(ctx)`.
- **Two front-ends.** For anything beyond CRUD — joins, unions, window functions, CTEs — drop to the explicit [`query`](query.md) builder on the *same* `Session`/transaction, rather than bending the ORM. A value fetched one way feeds the other.
- **`type:bytes`, `type:string` and `type:uint` work as in gorm.** They name a kind of value and give the column the type a `[]byte`, `string` or unsigned integer field has on the backend. gorm's other generic names, `bool`, `int`, `float` and `time`, go to the server as they are written, as any other `type:`: `float` is a single-precision column on MySQL, and Postgres's `time` holds a time of day. Leave the `type:` out to get the column type of the Go field.
- **A Go type's `GormDBDataType` method is not called**, since it takes a `*gorm.DB`. The column follows what the type's `Value` returns, as [everywhere else](declaring-models.md#the-type-of-a-column), so a `datatypes.JSON` field gets a text column where gorm makes a `JSON` or `JSONB` one. `GormDataType` counts where `Value` doesn't tell, and for `date`. An existing table is read and written as it is. When `AutoMigrate` creates a column whose Go type has such a method and names another type than LiteORM gives, it logs a warning with the table, the column and the type it made. Declare the column with `type:`, or give a type of your own a [`ColumnTypes` method](declaring-models.md#a-type-that-names-its-column); the type's name then holds for each database, as `GormDBDataType` did.
- **Shared index names form one composite index, as in gorm.** Fields tagged `index:idx_cv_file` (or `uniqueIndex:idx_a_b`) build one index over all of them, ordered by `priority:` and then field order. `sort:desc` makes a [descending column](indexes-constraints.md#descending-columns), and `length:` a [prefix index](indexes-constraints.md#prefix-lengths) on MySQL, as in gorm; the other backends index the whole column. gorm index sub-options LiteORM can't honor (`expression:`, `type:`, …) are an error when the model is resolved, never part of an index name. Unnamed indexes are named `ix_<table>_<column>` / `ux_<table>_<column>` rather than gorm's `idx_<table>_<column>`. `orm.UseNamingStrategy(orm.GormNaming)` gives gorm's names, [long ones](indexes-constraints.md#long-index-names) included. On a database gorm created none of this makes a difference: `AutoMigrate` matches existing indexes by definition (columns, order, direction, uniqueness, predicate), not by name, so it adopts gorm's indexes — including the index behind a gorm `unique` constraint — instead of adding duplicates. The one exception is on Postgres, where gorm's index on a nullable column keeps NULLs last: `AutoMigrate` leaves it in place and logs a line at `Info` at every start, and only a typed `ORDER BY` on that column is slower without the [model's NULL order](indexes-constraints.md#nulls-in-index-order). A gorm index the model doesn't match, such as per-column unique indexes where the model now declares one composite unique index, is listed in `orm.Diff`'s `RemovedIndexes` and offered by `orm.GenerateMigration` as a commented `DROP INDEX`.
- **A unique index on a soft-delete model is partial unless it says otherwise.** With a `softdelete` column, `unique` / `uniqueIndex` build a unique index over live rows only, so a soft-deleted row releases its value for reuse, where gorm's full unique index keeps it forever ([soft delete](soft-delete.md#unique-columns-are-freed-on-soft-delete) has the per-backend rules, MariaDB's full index included). On a database gorm created, `AutoMigrate` keeps gorm's full index, logs a warning and doesn't add the partial one, so the old behavior holds until you converge it: pass `orm.WithReplaceChangedIndexes()` and `AutoMigrate` replaces the index, or run the SQL `orm.GenerateMigration` emits. Either is safer than a hand-written list of drops, which leaves the table with neither index until `AutoMigrate` runs again ([why](migrations.md#using-hand-written-migrations-with-automigrate)). A gorm `unique` is a table constraint (`uni_<table>_<column>`) and is replaced the same way, except on SQLite, where it needs a table rebuild.
- **To keep gorm's full unique index, add `includeDeleted`.** A program that lets users restore deleted rows may rely on a deleted row keeping its value. LiteORM's index option [`includeDeleted`](soft-delete.md#keeping-the-value-of-a-deleted-row-taken) asks for that: `gorm:"uniqueIndex:idx_slug,includeDeleted"`, which gorm ignores, or `orm:"slug,uniqueindex:idx_slug:includedeleted"`. A plain `unique` becomes `uniqueIndex:,includeDeleted` or `uniqueindex::includedeleted`. The index gorm created then matches the model, so `AutoMigrate` neither warns nor replaces it. The porter writes the option on every unique index of a soft-delete model; take it out where you prefer the value to be free again.
- **`AutoMigrate` creates no foreign keys.** gorm's adds a constraint for each association; LiteORM's has none unless you ask, so on a new database an insert with the key of a missing parent succeeds. The constraints of a database gorm created stay. `orm.WithForeignKeys()` adds them for belongs-to fields. A `constraint:` in a gorm tag adds the one of its field, of any kind but a polymorphic one, with its `OnDelete` and `OnUpdate`; `constraint:-` means none, as in gorm. Under `orm.GormNaming` the constraints have [gorm's names](indexes-constraints.md#the-constraints-name), one given in a gorm tag included, so a later `DROP CONSTRAINT fk_orders_customer` finds them; without it the database names them. A tag on a has-many whose model has no belongs-to back needs both models in one `AutoMigrateAll`, else it is an error. A table that exists keeps the constraints it has: when they differ from a tag, `AutoMigrate` logs a warning. A migration that drops a constraint and leaves it to the next `AutoMigrate` to put it back needs [`orm.WithMissingForeignKeys()`](indexes-constraints.md#constraints-on-a-table-that-exists) there. On SQLite, where gorm rebuilds the table for that, LiteORM adds none: a migration that copies a table there has to copy its constraints. Where the two sides of a relation name different actions, gorm takes the has-many's and LiteORM returns an error. See [foreign keys are opt-in](indexes-constraints.md#foreign-keys-are-opt-in).
- **`AutoMigrate` makes the tables of the models you pass.** gorm also makes those of the models they refer to. Pass each of them to `AutoMigrateAll`; the join tables of their many-to-many relations are made with them.
- **A table name takes no schema.** gorm reads a `TableName()` of `"audit.events"` as the table `events` of the schema `audit`; LiteORM quotes it as one name. Put the tables of another schema on a connection whose default schema it is.
- **Unique columns admit many NULLs on SQL Server too.** There `AutoMigrate` builds a nullable column's unique index as a filtered one, `WHERE column IS NOT NULL`, where gorm's plain index accepts a single NULL; an index gorm created is a changed index, replaced as above. Tag a unique column that a foreign key references `not null` ([NULLs in a unique index](indexes-constraints.md#nulls-in-a-unique-index)).
- **A soft delete marks live rows with `NULL`.** A `gorm.DeletedAt` whose tag has a `zeroValue:`, and the `DeletedAt` of `gorm.io/plugin/soft_delete`, a number that is 0 in a live row, are schema errors. Move the column to a nullable time in a migration, or tag the field `softDelete:false`: then it is an ordinary column, `Delete` removes the row, and the conditions on it are yours to write. gorm itself ignores `softDelete:false` on a `gorm.DeletedAt`.
- **A version column is an `int64` and a condition.** By its methods, a field of type `optimisticlock.Version` (`gorm.io/plugin/optimisticlock`) makes gorm add the version to the `WHERE` of an update and count it up. LiteORM doesn't call them, and refuses the type rather than overwrite a newer row from a stale copy; so it does any type with a `CreateClauses` or `UpdateClauses` method. Declare the field as `int64`, which reads and writes the same column and the same JSON, and [name the version in the update](concurrency.md#optimistic-locking-with-a-version-column): `repo.Where("version = ?", read).Update(ctx, &v)`. A row that has `NULL` there needs a version first. While both libraries write the table, each notices the other's changes. `softDelete:false` in the tag takes the type as an ordinary column, without any check.
- **A ported soft-delete field is a `*time.Time`.** It is `nil` while the row is live, and its JSON is `null` or the time, as with `gorm.DeletedAt`; a `sql.NullTime` works too, but marshals to an object, `{"Time":…,"Valid":…}`. Code that reads `x.DeletedAt.Valid` or `.Time`, or assigns `gorm.DeletedAt{}`, no longer compiles: write `x.DeletedAt != nil`, `*x.DeletedAt` and `nil`. Two things change without an error: `==` between two such fields compares pointers, and a `json:",omitempty"` leaves a live row's field out, where gorm's type wrote `null`.
- **The soft-delete column is indexed.** `softdelete` implies a plain index on its column, the equivalent of the `index` on `gorm.Model`'s `DeletedAt`; gorm's existing `idx_<table>_deleted_at` is adopted rather than duplicated, so a database gorm created needs no SQL (see [soft delete](soft-delete.md#the-soft-delete-column-is-indexed)).
- **A soft delete also sets the update time.** `Delete` and `Restore` on a soft-delete model stamp its `autoupdatetime` fields in the same statement; gorm's soft delete writes only `DeletedAt`, so `UpdatedAt` keeps the time of the last edit there. Code that shows or compares `UpdatedAt` on deleted rows sees the time of the delete instead.
- **An upsert that updates always stamps the update time.** An `UpdatedAt` that is set is kept by an insert and replaced by an update in both. They differ in an upsert that names the column, `clause.AssignmentColumns([]string{"name", "updated_at"})`: gorm stores the value of the struct when it holds one, LiteORM's `DoUpdate("name", "updated_at")` the current time. `.Set(updated.ToRaw("?", updated.Proposed()))` stores the struct's.
- **A partial update leaves the update time alone.** gorm writes `UpdatedAt` with every `Update`, `Updates` and `Select(…).Updates`. `repo.UpdateOnly(ctx, &u, "name")` and a write under `repo.Only("name")` write the columns you name and no other, so name the update time as well: `repo.UpdateOnly(ctx, &u, "name", "updated_at")` stores the current time in it. `query.Update` stamps nothing: add `query.Col[time.Time]("updated_at").To(db.Now())` to its `Set`. A `repo.Update` and a `Save` of the whole row stamp it as in gorm.
- **A belongs-to struct never sets its foreign key.** gorm stores the key of the struct in the foreign key field, whatever that field holds, and inserts a struct that is a new row: `post.Author = other` and `Save(&post)` change the author. LiteORM writes the field, `post.AuthorID = other.ID`, and ignores the struct beside it. Only an insert whose foreign key is zero while the struct is set is an error; an update says nothing, since a row that was loaded with its relations is saved as it is. Look for assignments to a relation field before a `Save`.
- **Linking rows leaves the owner alone.** gorm's `Association("Tags").Append(…)` also sets `UpdatedAt` of the owner; `AssociationOf` and `Attach` write only the link. `repo.UpdateOnly(ctx, &u, "updated_at")` stamps the owner.
- **`precision:` and `scale:` in a gorm tag give a new column gorm's type.** A float with `precision:10;scale:2` is a `NUMERIC(10,2)` on Postgres and a `DECIMAL(10,2)` on MySQL, MariaDB and SQL Server, which round what is stored to two decimals; without a `scale:` they round to a whole number. A time with `precision:3` keeps milliseconds. SQLite has neither type and stores the value as it is, as with gorm. A `type:` in the tag comes first, `precision:` on any other field has no effect, and the orm tag has only `type:`. A column that exists keeps its type.
- **A type's `GormValue` method is not called.** gorm writes the SQL expression it returns in place of the value. LiteORM stores what `Value` returns; for an expression, use `ToRaw` in a [`query.Update`](query-writing.md).
- **`size:` takes an integer or `max`.** `size:max` and a negative size are text with no limit, as in gorm. Any other value that is not an integer, which gorm also reads as no limit, is an error when the model is resolved. On an integer field gorm's `size:` picks the width of the column, so a `uint` with `size:32` is an `int unsigned` on MySQL. LiteORM ignores it there and makes a `bigint` of an unsigned field; name a narrower column with `type:`, and gorm's `bigint unsigned` where a `uint64` goes above `math.MaxInt64`, which is [refused for any other column](../reference/dialects.md#column-types).
- **A `UNIQUEIDENTIFIER` is read as the id it is.** gorm hands a `uuid.UUID` field the server's bytes, whose first three groups are reversed, so the field holds another id than the one stored, and a string field gets 16 raw bytes. Here both get the id. If your code reverses the bytes itself, in a `Scan` method for one, take that out. See [SQL Server ids](../reference/dialects.md#sql-server-ids).
- **`size:` on a `[]byte` field makes a `VARBINARY(n)` on SQL Server too.** gorm does so on MySQL only, and makes every binary column a `VARBINARY(MAX)` on SQL Server, which can't be a key or an index column. In a database gorm made there the column stays as it is, but a new one refuses a value longer than `n` bytes, so check the size of such fields, or tag them `size:max`.
- **A nil slice in a `serializer:json` field is `NULL` in both.** In a `not null` column gorm stores an empty string and LiteORM `null`; both read either as nil. There a nil pointer, for which gorm stores an empty string as well, is an `ErrNotNull`.
- **Text without a `size:` is 255 characters on MySQL and SQL Server.** gorm makes an unindexed one unlimited; tag the field `size:max` to keep that. A `serializer:` field has no limit in either. The porter's notes list the fields.
- **`CreatedAt` / `UpdatedAt` are stamped by name under `GormNaming` only.** gorm stamps an untagged `CreatedAt` and `UpdatedAt` of a time or integer type, a `type LocalTime time.Time` included, whatever its `Value` returns (gorm leaves out one stored as text); LiteORM does the same under `orm.GormNaming`, while `NativeNaming` stamps only fields tagged `autocreatetime` / `autoupdatetime`. The porter adds those flags to the `CreatedAt` / `UpdatedAt` fields it ports, so a ported model stamps them under either strategy. An integer field is stamped with the Unix time in seconds, or in milliseconds and nanoseconds with `:milli` and `:nano`, as gorm does; a unit on a time field, which gorm ignores, is a schema error.
- **The zero time doesn't fit a MySQL `TIMESTAMP`.** gorm sends a zero `time.Time` as `0000-00-00`, which a server without `NO_ZERO_DATE` takes, MariaDB by default. LiteORM sends `0001-01-01 00:00:00`. That is error 1292 in strict mode, and `0000-00-00` without it. The `DATETIME` columns LiteORM makes hold the zero time; for a `TIMESTAMP` that can be unset, use a `*time.Time`.
- **A nil pointer to an embedded struct is stored as an empty one.** For a nil `Address *Address` tagged `embedded`, gorm stores `NULL` in its columns and leaves the pointer nil. LiteORM stores `''` and `0`, and the write and every read allocate the struct. Where "no address" matters, make the fields inside the struct pointers; see [embedded structs](declaring-models.md#embedded-structs).
- **An unexported embedded struct is flattened.** An anonymous embed of an unexported struct type (`type base struct{ ID int64 }` embedded as `base`) contributes its exported fields as columns, the way Go promotes them; gorm leaves such an embed out. Tag it `gorm:"-"` to leave it out here too.
- **Relations inside an embedded struct have no path.** gorm preloads the `Country` of a struct embedded as `Postal` with `Postal.Country`. Here it is `Country`, and two of that name are an error; see [relations of embedded structs](associations.md#overriding-the-inferred-keys).
- **`autoIncrement` in a composite key.** The database generates the column when the field is zero, as with gorm, but not on SQLite, which can't generate a part of a key. There gorm makes the column the whole primary key and leaves the other parts out of it; LiteORM keeps the key as declared and returns an error that names the field when it isn't set. For a SQLite table made by gorm, tag only that column as the key. MySQL and MariaDB get the index they need for a column that isn't the first of the key. See [composite keys](composite-keys.md#a-part-the-database-generates).
- **No relation over two columns.** gorm joins `foreignKey:TenantID,UserID;references:TenantID,ID`, and a `many2many` between models with composite keys. LiteORM's relations use one column on each side, and a model with such a field is an error, also for `AutoMigrate`. So is `foreignKey:UserID` alone when the key it refers to is a composite one: gorm joins on its `id` and so gives two tenants each other's rows: if the `id` is unique without the rest of the key, say `references:ID`. Tag the field `gorm:"-"`, read its rows with a condition on both columns, `repo.Where("tenant_id = ? AND user_id = ?", u.TenantID, u.ID).Find(ctx)`, and give a join table a model of its own. See [composite keys and associations](composite-keys.md#composite-keys-and-associations).
- **The owner id of a polymorphic relation has the type of the owner's key.** With `OwnerID string` and an integer key gorm makes the column a number; LiteORM returns an error. Declare `OwnerID` with the key's type.
- **`autoIncrement` outside the key.** An insert stores a value that is set and leaves 0 to the database, as with gorm. Two things differ. A full `Update` or `Save` doesn't write a 0, which gorm's `Save` does, and on SQL Server, which can't change such a column, they leave it out. On SQLite, which generates nothing but the primary key, an insert that doesn't set the field is an error. See [a counter outside the key](conventions.md#a-counter-outside-the-key).
- **Two fields on one column.** gorm uses the least nested one and never stores the other. LiteORM does the same when Go itself hides the other, a field of the same name in an anonymously embedded struct, and reports an error naming both fields otherwise.
- **Normalized errors.** Constraint and not-found errors map to portable sentinels (`liteorm.ErrUnique`, `ErrNoRows` — which *is* `sql.ErrNoRows`); test with `errors.Is` or the [`Is…` helpers](errors.md). There is no `TranslateError` to turn on, and the driver's error stays in the chain. The constraint's name, for which gorm code reads the driver's error or its text, is in [`liteorm.ViolationOf(err)`](errors.md#finding-out-which-constraint).

### Transactions

gorm's `db.Transaction` maps to `liteorm.Transaction(ctx, db, fn)`: it commits when `fn` returns nil and rolls back on an error or panic. `liteorm.TransactionRetry` takes the same closure and re-runs it on a fresh transaction after a normalized serialization, deadlock or lock-timeout failure. You can still drive a transaction directly (a nested `Begin` is a savepoint) when you want manual control:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	return orm.NewRepo[User](tx).Create(ctx, &u)
})
```

See [Transactions](transactions.md).

### Package by package

A large program needn't move in one step. Let LiteORM open the pool and open gorm on it, and a package that has moved can work in the transactions of one that hasn't:

```go
db, err := sqlite.Open(ctx, dsn)
sqlDB, _ := sqlite.SQLDB(db)
g, err := gorm.Open(&gormsqlite.Dialector{Conn: sqlDB}, &gorm.Config{})

// lite returns the transaction that tx is in as one of db.
func lite(db *liteorm.DB, tx *gorm.DB) (*liteorm.Tx, error) {
	conn, ok := tx.Statement.ConnPool.(*sql.Tx)
	if !ok {
		return nil, fmt.Errorf("%T is no transaction", tx.Statement.ConnPool)
	}
	return sqlite.WrapTx(db, conn)
}
```

Move the packages that others call first. Their functions take a `liteorm.Session` or a `liteorm.Transactor`, which is what they take at the end of the port too, and a caller on gorm passes `lite(db, tx)`:

```go
err := g.Transaction(func(tx *gorm.DB) error {
	if err := tx.Create(&order).Error; err != nil {
		return err
	}
	ltx, err := lite(db, tx)
	if err != nil {
		return err
	}
	return audit.Record(ctx, ltx, "ordered "+order.Item) // on LiteORM
})
```

gorm still ends the transaction. The savepoint gorm opens for a nested `Transaction` and those of LiteORM nest. MySQL and SQL Server work the same way with their own `SQLDB` and `WrapTx`. On Postgres gorm goes through `database/sql` and LiteORM through pgx, so gorm needs a small pool type that begins its transactions with pgx; [`examples/withgorm`](../../examples/withgorm/) has it. There, only a transaction that gorm begins can be shared, so a package on LiteORM can't call one on gorm inside its own.

Two things change for the gorm half. On MySQL and MariaDB, `Open` turns on [`clientFoundRows`](connecting.md), so gorm's `RowsAffected` counts the rows a write matched, not those it changed. On Postgres the connections are pgx's, so `g.DB()` reports no pool figures; read them from `postgres.Pool(db)`.

## Names: opening a gorm database

gorm and LiteORM's native naming agree on most names (`UserID` → `user_id`) but split runs of capitals differently (`TLSMode` is `tls_mode` in gorm, `tlsmode` natively), and gorm pluralizes table names. A field that carries a `gorm:"..."` tag keeps gorm's column name; for the untagged fields and the tables of a model you carry over unchanged, call `orm.UseNamingStrategy(orm.GormNaming)` once at startup or name them explicitly, and `AutoMigrate` errors rather than adding a column under the other naming. [Conventions](conventions.md#column-naming) has the full rules, relation keys included ([foreign-key naming](conventions.md#foreign-key-naming)).

```go
orm.UseNamingStrategy(orm.GormNaming) // once, before any model is used

type ALBSnippet struct { // table alb_snippets
	ID      uint
	TLSMode string // column tls_mode
}
```

The strategy holds for the whole process, and a statement uses the one in force when it runs. So set it before any model is used, `AutoMigrate` included, or the first tables get the native names. In a program that opens its database in several places, such as a server, a command and the tests, an `init` function of the package with the models is the safe place.

## Times in a SQLite database

SQLite has no time type. It keeps the text a driver writes and compares times as text, so two times compare correctly only when they are written in one format and one zone. A gorm driver writes a `time.Time` in the zone it has in Go, which for `time.Now()` and gorm's own timestamps is the server's; LiteORM writes every time in UTC. The same instant, noon in New York:

| Written by | Text in the column |
| --- | --- |
| `gorm.io/driver/sqlite` (`mattn/go-sqlite3`), `glebarez/sqlite`, `libtnb/sqlite` | `2024-07-01 12:00:00-04:00` |
| `ncruces/go-sqlite3/gormlite` | `2024-07-01T12:00:00-04:00` |
| LiteORM | `2024-07-01 16:00:00 +0000 UTC` |
| LiteORM with `_time_format=sqlite` | `2024-07-01 16:00:00+00:00` |

LiteORM reads all of them as the right instant, so a ported program looks fine. A comparison or an `ORDER BY` in SQL over old rows goes wrong without an error, though: `expires_at <= ?` is off by the zone's offset, and `=` never matches. The other way round, `mattn/go-sqlite3` reads LiteORM's default text as the zero time, without an error, and `gormlite` fails on it, so a database the gorm version of the program may open again needs `_time_format=sqlite`, which all of these drivers read. Decide what to do before the ported program first writes to the database, or its rows mix with the old ones.

**Convert the rows once.** This is the lasting fix: the database holds UTC, as any other LiteORM database does, and works whatever zone the server is in. Open it with the format every driver reads, and write each time back as it was read:

```go
db, err := sqlite.Open(ctx, "file:app.db?_time_format=sqlite") // now and from here on

err = liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	clients, err := query.Select[Client](tx).All(ctx)
	if err != nil {
		return err
	}
	for _, c := range clients {
		_, err := query.Update[Client](tx).Filter(query.Col[uint]("id").Eq(c.ID)).
			Set(query.Col[time.Time]("created_at").To(c.CreatedAt), query.Col[*time.Time]("last_used").To(c.LastUsed)).
			Exec(ctx)
		if err != nil {
			return err
		}
	}
	return nil
})
```

Do it for every table with a time column, soft-deleted rows included, and before anything else writes. `query.Update` leaves an `UpdatedAt` alone, where `Repo.Update` would stamp it. The gorm version of the program still reads the converted rows, but its own comparisons over them are then the ones that go wrong.

**Or keep writing what gorm wrote.** For the drivers of the first row of the table, open the database with the zone and the format they used:

```go
db, err := sqlite.Open(ctx, "file:app.db?_timezone=Local&_time_format=sqlite")
```

Both parameters are needed: with the zone alone, `=` and times less than a second apart still go wrong. New rows then match the old ones, and the gorm version of the program can open the database again. It also keeps what was wrong with the old behavior:

- The zone has to stay the one the rows were written in. When the server's zone changes, comparisons with the older rows are off by the difference, as they were with gorm. A fixed name, `_timezone=America/New_York`, at least keeps LiteORM's side from changing with the machine.
- In a zone with daylight saving time, times in the hour that repeats in autumn don't sort by instant.
- The zone holds for every time in the database. A value the program wrote in another zone, such as `time.Now().UTC()`, keeps its own offset in the old rows, while new ones get the zone of the DSN, so the two compare wrongly on a server that isn't in UTC.
- Text without a zone, such as what `CURRENT_TIMESTAMP` writes, is read as a time in that zone, though SQLite wrote it in UTC. Bind the time from Go instead.
- A time is returned in that zone, whatever offset the row has; gorm's drivers return the offset of the row.

There is no such setting for the format of `gormlite`; convert those rows.

## Times in a Postgres database

gorm makes a `timestamptz` column for a `time.Time`, which both read alike. A column with `type:timestamp` has no zone. gorm stores the wall clock a time shows in the zone it has in Go, and with `TimeZone=Europe/Berlin` in the DSN reads it as a time in Berlin; without that, as UTC. LiteORM stores and reads UTC there, whatever zone the time has in Go, or the zone that an option names; it doesn't look at the DSN:

```go
db, err := postgres.Open(ctx, dsn, postgres.WithTimestampLocation(berlin))
```

Leave `TimeZone` in the DSN, since it still decides what the server's own `now()` puts into such a column. Without `TimeZone`, gorm mixed what it stored when the program's times weren't in UTC, as `time.Now()` isn't on a server in Berlin: name the server's zone in the option to go on with such rows, or [convert them to UTC](connecting.md#timestamp-columns) once.

Look for a time type whose `Scan` turns a time in UTC into local time, a common way around this in gorm programs. On such columns it needs `postgres.WithTimestampLocation(time.Local)`. Without the option, what LiteORM writes [reads back shifted](connecting.md#timestamp-columns), and a filter on a time misses rows that gorm wrote.

## How gorm tags are read

The keys of a `gorm:"..."` tag mean what they mean to gorm, and most have an `orm` option of the same name (see [the tag grammar](declaring-models.md#the-tag-grammar)). Where a value reads differently in the two tags, the gorm tag follows gorm:

- **Flags.** A bare key sets a flag, and so does any value but an empty one and `false` (in any letter case): `autoCreateTime:0` stamps and `notNull:off` is `NOT NULL`, while `primaryKey:` and `primaryKey:false` are no key. In an `orm` tag `false`, `off`, `no` and `0` all turn a flag off. `gorm:"primaryKey;autoIncrement:false"` is therefore a caller-assigned integer key, like `orm:"id,pk,noauto"`.
- **Indexes.** The `index` and `uniqueIndex` entries declare no index when the last `index` entry and the last `uniqueIndex` entry are each empty (`index:`), and an index's `unique` option makes it unique for any value but an empty one.
- **Ignored fields.** `-` and `-:all` skip the field. `-:migration` keeps it as a [`nomigrate`](declaring-models.md#the-tag-grammar) column. Any other value, an empty one (`-:`) included, leaves the field as it is.
- **Permissions.** `->` and `<-` mean the same in both tags: see [read and write permissions](declaring-models.md#read-and-write-permissions).
- **Time stamps.** Under `GormNaming` an untagged `CreatedAt` or `UpdatedAt` is stamped by its name. `autoCreateTime:false` or `autoCreateTime:` opts the field out; `autoCreateTime:0` stamps.
- **Defaults.** `default:(-)`, the default of a column that a migration must not declare, means the same in both tags. A field tagged `->` as well, a generated column, is read back by `Create` where the server returns the row it wrote, as gorm does, and so is [any other read-only column](declaring-models.md#columns-the-database-computes) that isn't tagged `-:migration`.
- **Unknown keys** are ignored, where an `orm` tag rejects them.

## The automated path

You don't have to rewrite tags by hand. The codegen porter, `gen.PortSource` for one file and `gen.PortPackage` for a package's model files together, rewrites `gorm:"..."` tags into native `orm:"..."` tags, turns `gorm.DeletedAt` into a `*time.Time` tagged `softdelete` and writes gorm's column and table names out, so a gorm codebase can drop the `gorm.io/gorm` dependency and keep reading the same database. A struct field ports as a column or an association as the `orm` package reads its original tags, so the ported model keeps the columns and relations of the gorm-tagged one; [the gorm porter](codegen.md#the-gorm-porter) lists every rewrite and the notes it returns, and the runnable [`examples/gormport`](../../examples/gormport/) ports a model and runs it live.

Give the porter the files that declare your models, and no others: it can't tell a table from a struct that a query scans into or a request is decoded from, and gives those tags and a `TableName` too.

Before you call the port finished, build and vet it with every build tag the repository uses (`grep -rn '^//go:build' --include='*.go' .` lists them): a test server or a tool behind a tag isn't compiled otherwise, and may still call gorm.

## See also

- [ORM models](orm.md) · [Associations](associations.md) · [Soft delete](soft-delete.md) — the declarative front-end in depth.
- [Cheat sheet](../reference/cheatsheet.md) — the whole surface at a glance.
- [Recipes](recipes.md) — common tasks, copy-paste.
