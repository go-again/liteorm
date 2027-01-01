# Migrations

LiteORM has a deliberately two-track schema story. Additive changes — a new table, a new column, the indexes a model needs — are safe to apply automatically and do so via `AutoMigrate`. Destructive or ambiguous changes — dropping a column, retyping one, renaming a column — are never applied silently (a table rename you declare on the model is adopted, see [Renaming a model's table](#renaming-a-models-table)); they are emitted as reviewable SQL that you read, edit, and run through a migration runner on your own schedule. The two halves connect: a diff against your live database produces an up/down SQL pair that drops straight into the runner.

This guide covers both halves: the `orm` schema sync and diff helpers, and the standalone `liteorm.org/migrate` runner.

## Additive sync with AutoMigrate

`orm.AutoMigrate[T]` brings the table for a single model `T` into being and keeps it in sync, additively only. Most apps have several models, so the call you'll usually reach for is **`orm.AutoMigrateAll(ctx, sess, []any{A{}, B{}, …})`**, which migrates a whole set in one go, in the dependency order you list them. It takes the same options as `AutoMigrate`, and each applies to every model of the set (see [Options for a set of models](#options-for-a-set-of-models)). Either way, a table that does not exist is created (with its indexes and any many-to-many junction tables), and an existing table gains a column for any model field the database is missing, and any index the model declares that the database has no equivalent of; neither ever drops a column or alters a type — those are reviewable migrations, covered below. A field tagged `nomigrate` (gorm `-:migration`) is outside both: it is read and written like any column, but `AutoMigrate` never creates it, and `Diff` and `GenerateMigration` never add, drop or retype it — for a column managed elsewhere. Whether a table exists is read from the database catalog; if that read fails (a permission error, a canceled context), the call returns the error, naming the table, rather than treating the table as absent.

```go
import "liteorm.org/orm"

type User struct {
	ID    int64
	Email string `orm:"email,unique,notnull"`
	Name  string
}

func (User) TableName() string { return "users" }

// Migrate every model your app defines, in dependency order — the usual call:
if err := orm.AutoMigrateAll(ctx, sess, []any{User{}, Post{}, Comment{}}); err != nil {
	return err
}

// Or a single model, when that's all you need:
if err := orm.AutoMigrate[User](ctx, sess); err != nil {
	return err
}
```

Because `AutoMigrate` iterates the *model* and never the live database, "never drop" is structural: there is no code path that removes a column you stopped mentioning. On a soft-delete model, unique indexes are scoped to live rows so a soft-deleted row stops occupying the unique key; see [soft delete](soft-delete.md#unique-columns-are-freed-on-soft-delete) for how each backend builds them.

A column added to a table with rows holds its `default:` in them, on every backend, and `NULL` when the tag names none. A field of a plain type [can't read a `NULL`](declaring-models.md#a-struct-is-a-table), so give a new column a default, or a type that can hold `NULL`, such as a pointer. SQLite adds a column to a table with rows only when its default is a constant, so not with `default:(CURRENT_TIMESTAMP)`.

The column gets the `check:` of its tag too, and `AutoMigrate` returns `liteorm.ErrCheck` when the default breaks it in the rows that exist (MariaDB doesn't look at them). It gets the `NOT NULL` of `notnull` when the tag names a default other than `null`. Without one the rows that exist have no value for it, so the column is nullable: set `NOT NULL` in a migration once every row has one. Neither is added to a column that exists already, and `Diff` doesn't compare them.

`AutoMigrate` won't add a column that only differs from an existing one by naming convention. If the model resolves a field to `tlsmode` while the table has `tls_mode` (gorm's name for `TLSMode`), or the reverse, it returns an error naming the field and both columns and runs no DDL on that table, instead of adding an empty duplicate that hides the data. Name the column explicitly or pick the matching [naming strategy](conventions.md#column-naming). `GenerateMigration` lists such a field as a `-- naming collision` comment rather than an `ADD COLUMN`.

Index sync is also additive: an `index` or `unique` tag you add to a model that already has a table is realized on the next `AutoMigrate`. Live indexes are matched by definition — same ordered columns, uniqueness, predicate, [direction](indexes-constraints.md#descending-columns) and, on Postgres, [NULL order](indexes-constraints.md#nulls-in-index-order) — not by name, so an equivalent index created under another name (by hand, or by another tool) is adopted rather than duplicated. A live index of another kind than a plain `CREATE INDEX` builds (a Postgres hash or GIN index, a MySQL `FULLTEXT` index, a SQL Server columnstore index, …) is equivalent to none, so a model index over its columns is created beside it; under the model index's name it is a changed index that stays. A live index the model supersedes (same columns and uniqueness with a different predicate, direction or NULL order, or the model index's name with a different definition) is left alone, with a line in the log, unless you ask for it to be replaced (see [Changed indexes](#changed-indexes)); nothing is created that would collide with it — no index is ever created under a name a live index holds. Removing an index is *not* automatic either: the live index of a dropped tag matches no model index, so `Diff` reports it in `RemovedIndexes` and `GenerateMigration` emits its `DROP INDEX` commented out for review — never a silent `DROP INDEX`. See [indexes & constraints](indexes-constraints.md#existing-indexes-are-matched-by-definition).

A [soft-delete](soft-delete.md) model also gets a plain index on its soft-delete column, built at startup on a table that lacks one; see [soft delete](soft-delete.md#the-soft-delete-column-is-indexed) to create it ahead of time on a large table.

`AutoMigrate` is a good fit for development and for additive production rollouts. When a change is destructive, reach for the diff helpers.

### Changed indexes

A changed index is a live index that enforces another rule, or keeps another order, than the model index it stands in for. The usual one is a full unique index, made before the model had soft delete, where the model declares a unique index over live rows: until it is replaced, a soft-deleted row keeps its value. If that is what you want, declare the index with [`includedeleted`](soft-delete.md#keeping-the-value-of-a-deleted-row-taken), and the full index is the model's. On Postgres an index in another [NULL order](indexes-constraints.md#nulls-in-index-order) than the model's is one too, over a nullable column in the server's own order or over a `notnull` one with `NULLS FIRST`: it holds the right rows, but typed ordering can't use it. To keep it and have the model agree, give the index option [`nullslast` or `nullsfirst`](indexes-constraints.md#choosing-the-place-of-nulls). So is an index with another [direction](indexes-constraints.md#descending-columns) than the model's, on every backend, one with another [prefix length](indexes-constraints.md#prefix-lengths) than the model declares (MySQL, MariaDB), and a unique index with an undeclared prefix length or `NULLS NOT DISTINCT` (Postgres), which refuses other rows than the model's. `AutoMigrate` succeeds and leaves the live index in place, so the database keeps using it. There are three ways to learn of it and act on it:

- **The log.** `AutoMigrate` writes one warning per changed index to the session's logger, with the attributes `table`, `live_index`, `model_index` and `difference` (such as `predicate: live none, model "deleted_at" IS NULL`), and `kept` for an index that is left in place even when you ask for replacement. A difference in NULL order alone is logged at `Info`: the index enforces the model's rule, and at most a typed order is slower without it.
- **`orm.WithChangedIndexReport(fn)`** calls `fn` with the `orm.IndexChange` of each one, the same value `orm.Diff` lists in `ChangedIndexes`, for an application that should alert or refuse to start.
- **`orm.WithReplaceChangedIndexes()`** replaces it: `AutoMigrate` drops the live index and creates the model's.

```go
err := orm.AutoMigrateAll(ctx, sess, []any{User{}, Post{}}, orm.WithReplaceChangedIndexes())
```

Replacing is off by default, because a stricter index can refuse writes the old one allowed and building one on a large table takes time. A replacement is all or nothing: on SQLite, Postgres and SQL Server it runs in a transaction, on MySQL it is one `ALTER TABLE` statement, so when live rows already break the model's index, the call returns the error and the old index is still there. Only a changed index is ever replaced; a live index the model doesn't declare at all is never dropped. Two kinds are left and reported even with the option, and `IndexChange.Kept` gives the reason: a `UNIQUE` table constraint on SQLite, which can't be dropped in place, and a unique index with `NULLS NOT DISTINCT` or with a prefix length where the model declares none, because replacing it would let in rows the database refuses today ([why](indexes-constraints.md#existing-indexes-are-matched-by-definition)). An index a foreign key needs is not replaced either, nor is one with a property that could not be restored afterward, such as a Postgres `hash` index or a SQL Server fill factor: `AutoMigrate` returns an error naming the index and the foreign key or the property before it changes the table ([indexes & constraints](indexes-constraints.md#indexes-that-cant-be-restored) lists them).

On MySQL a foreign key can block every change of the table it references, a replacement or an added column alike. `AutoMigrate` detects that and returns an error naming the foreign key before it changes the table; see [a foreign key that references a non-unique key](indexes-constraints.md#a-foreign-key-that-references-a-non-unique-key-on-mysql).

### Options for a set of models

`AutoMigrateAll` applies its options to every model you pass. An option that names one model's parts is an error, returned before anything changes:

- `WithPreviousTableNames` always: declare the names with the model's [`PreviousTableNames` method](#renaming-a-models-table), or migrate that model with `AutoMigrate[T]`;
- `WithLOBChunkSize`, `WithLOBCompression` and `WithLOBDedup` when a model of the set has no `orm.LOB` field of the name given. When every model has one, the option applies to all of them.

### Starting several instances at once

Several processes, or several goroutines, may run `AutoMigrate` on one database at the same time. When a table needs a change, the change is made under a lock that serializes every `AutoMigrate` of that database (SQLite's write lock, an advisory lock on Postgres, a named lock on MySQL, an application lock on SQL Server), after the catalog has been read again, so each change is made once and the later callers find nothing left to do. A table that already matches its model is only read, without a lock. On SQLite, Postgres and SQL Server the changes to one table also run in one transaction (a savepoint when you pass a transaction), so a failure leaves the table as it was; on MySQL, which commits each DDL statement, the statements before the failure stay applied, and running it again does the rest. `AutoMigrateAll` works through its models one at a time, so a failure leaves the models before it migrated.

Inside your own transaction on Postgres or SQL Server the lock is held until that transaction ends, so keep it short: other instances wait for it.

### Foreign-key constraints (opt-in)

By default LiteORM ships relations as plain columns — no `FOREIGN KEY` constraints — so additive migration and bulk loads stay simple. When you do want them enforced, opt in for every belongs-to relation of the model with an option, or for one relation of any kind with its tag, which can also say what a delete does to the referring rows:

```go
err := orm.AutoMigrate[Order](ctx, sess, orm.WithForeignKeys())

type Order struct {
	ID         int64
	CustomerID int64     `orm:"customer_id"`
	Customer   *Customer `orm:"fk:customer_id,ondelete:cascade"` // or constraint:fk
}
```

Constraints are emitted only into a *newly created* table, so migrate the referenced table first. A table that already exists is left alone: for a constraint a tag declares, `AutoMigrate` logs a warning when the table lacks it or has it with other actions, and `GenerateMigration` writes a comment. `orm.WithMissingForeignKeys()` adds the missing ones, except on SQLite: see [constraints on a table that exists](indexes-constraints.md#constraints-on-a-table-that-exists). The actions, constraints declared on a has-many or many-to-many field, and what each backend refuses are in [foreign keys are opt-in](indexes-constraints.md#foreign-keys-are-opt-in).

### Renaming a model's table

Changing a model's table name — editing `TableName()`, or switching naming conventions — would otherwise leave the data behind: `AutoMigrate` sees no table under the new name and creates an empty one. Declare the names the table had before, and `AutoMigrate` adopts the old table instead, by renaming it to the current name before it creates or syncs anything:

```go
type Snippet struct {
	ID   int64
	Body string
}

func (Snippet) TableName() string            { return "snippets" }
func (Snippet) PreviousTableNames() []string { return []string{"alb_snippets"} }

// or per call, without touching the model:
err := orm.AutoMigrate[Snippet](ctx, db, orm.WithPreviousTableNames("alb_snippets"))
```

The method and the option merge — every name from either is a candidate (a repeat, or the current name, is skipped; on SQLite and SQL Server names compare ignoring case). Only base tables in the connected schema count: a view, or a same-named table in another Postgres or SQL Server schema, is never adopted. What happens depends on what exists:

| Previous table | Current table | `AutoMigrate` |
| --- | --- | --- |
| absent | any | nothing to adopt; the usual create or sync |
| present | absent | renames previous → current |
| present | present, empty | drops the empty current table, then renames previous → current |
| present (with rows or empty) | present, with rows | error saying which tables hold rows; nothing is touched, tables are never merged |
| several present | — | error naming them; nothing is touched |

When the current table has rows and the previous one is empty, the error says so: drop the empty previous table, or remove it from the previous names, and the next run proceeds.

The rename keeps everything the database ties to the table: its rows and ids, its autoincrement sequence (the next insert continues where the old table left off), its indexes, and the foreign keys other tables hold against it — SQLite, Postgres, MySQL (InnoDB) and SQL Server all re-point those as part of the rename. Indexes keep the names they had. Once the old table has been renamed it no longer exists, so later runs are a no-op and the declaration can stay in place.

`AutoMigrateAll` plans every adoption in the set first and applies them as one unit before it creates any table, so a foreign key from one renamed table to another still resolves. Empty current tables are dropped before any rename, referencing tables first, so foreign keys between them (left by a build that ran once before the previous names were declared) never block a drop. Two cases still do on Postgres, MySQL and SQL Server: an empty current table referenced by a foreign key from a table that isn't being dropped, and empty current tables that reference each other in a cycle. The DROP then fails, the error names the tables whose foreign keys stand in the way, and (except on MySQL) the whole adoption rolls back; drop those constraints or tables and run it again. SQLite lets the drop through, and the reference then points at the adopted table. If any adoption in the set is invalid — including two models claiming the same previous table — the error comes before anything changes. With `AutoMigrateAll` only the `PreviousTableNames` method declares previous names, since the `WithPreviousTableNames` option names one model's; use `AutoMigrate[T]` with that option when you can't touch the model.

**Atomicity and concurrency.** On SQLite, Postgres and SQL Server, whose DDL is transactional, the drops and renames run in one transaction (a savepoint when you pass a transaction). It first takes a write lock — on SQLite the database's, with a statement that touches no table and so runs no trigger or foreign key check; on Postgres and SQL Server a lock that blocks all access (ACCESS EXCLUSIVE on Postgres, TABLOCKX on SQL Server) on each table it will drop or rename, the lock the DROP and the rename need anyway (SQL Server raises it to a schema lock, which no other writer can hold by then), so the transaction never has to upgrade a weaker one while another session waits on it — then checks the state again under the lock, so several processes starting at once serialize: the first adopts, the others find nothing left to do — none acts on a plan made before the lock and drops a table another just adopted, or a row written meanwhile. On SQL Server, sessions that read with row versioning (`READ_COMMITTED_SNAPSHOT` on, or `SNAPSHOT` isolation) take no shared lock, so they keep reading the last committed rows until the drop or rename; only writers wait. If the check under a table lock needs a table that wasn't locked (another process created the current table in between), the attempt rolls back and starts over; after three such attempts `AutoMigrate` returns an error matching `orm.ErrAdoptionContended` (test it with `errors.Is`), having changed nothing, and running it again once the concurrent schema changes are done finishes the job. A failure part way rolls every drop and rename back. MySQL commits each DDL statement implicitly, so there `AutoMigrate` holds only the named lock described in [Starting several instances at once](#starting-several-instances-at-once): concurrent `AutoMigrate` calls still serialize, but a session that writes to the empty current table just before it is dropped isn't kept out, a failure part way leaves the statements before it applied (re-running finishes the job), and the rename commits any transaction you had open on the session.

**SQLite foreign keys.** SQLite re-points foreign keys in other tables during the rename unless the connection has `PRAGMA legacy_alter_table=ON`; with that legacy setting (and `foreign_keys=OFF`) the references keep the old table name and break. LiteORM's SQLite backend leaves the legacy setting off.

Adoption refuses, before touching anything, when the rename would lose track of data keyed by the table name:

- `orm.LOB` content stores that exist under the previous table's name, or under an empty current table's name — a store is named after the table (`<table>_<column>`), so renaming the table alone would orphan its content. A model whose LOB fields have no store yet adopts normally, and `AutoMigrate` then provisions the stores under the new name;
- search sidecar tables that exist under the previous table's name, or under an empty current table's name — the FTS5/vec0 tables and their triggers are bound to the table name. Drop them with `orm.DropSearchIndexes`, called with the model as declared under the table name the sidecars belong to (a copy of the model with the previous `TableName()` for the previous table's), adopt, and let `AutoMigrate` provision them again. A model that declares search indexes but has no sidecars yet adopts normally. Either way a newly provisioned sidecar starts empty: it indexes rows written from then on, so fill it from the adopted rows with [`search.Rebuild`](sqlite-search.md#indexing-existing-rows);
- a polymorphic relation whose type value defaults to the owner's table name, while child rows still carry the old name — pin it with `polymorphicvalue:<old name>` on the relation tag and the adoption goes ahead.

Move those tables with a reviewable migration instead.

## Inspecting and diffing the live schema

`orm.IntrospectColumnTypes` lists the names and types of the existing columns of a table through the dialect's introspection capability, as `orm.ColumnInfo` values; `orm.IntrospectColumns` fills in each column's nullability, default and primary-key position too. Both return an empty slice for a table that does not exist. `orm.IntrospectAllColumns` and `orm.IntrospectAllForeignKeys` read every table in one query, as maps by table name. Where a dialect can't tell, each of the `Introspect` functions returns an error that matches `liteorm.ErrUnsupported`; the four dialects of LiteORM can.

```go
cols, err := orm.IntrospectColumnTypes(ctx, sess, "users")
for _, c := range cols {
	fmt.Println(c.Name, c.Type)
}
```

`orm.Diff[T]` compares model `T` against the live table and reports the difference as `orm.Changes`:

```go
ch, err := orm.Diff[User](ctx, sess)
if ch.Empty() {
	// model and table already agree
}
// ch.Added          — fields in the model, missing in the DB (additive)
// ch.Removed        — columns in the DB, missing from the model (destructive to drop)
// ch.Changed        — columns whose type the model changed (reviewable: From/To)
// ch.AddedIndexes   — model indexes with no equivalent live index (additive)
// ch.ChangedIndexes — live indexes the model supersedes (reviewable: Live/Model)
// ch.RemovedIndexes — live indexes no model index matches (destructive to drop)
```

`Added` and `AddedIndexes` are what `AutoMigrate` would apply; `Removed`, `Changed` and `RemovedIndexes` are what it will never touch, and `ChangedIndexes` what it replaces only with `WithReplaceChangedIndexes`. Each `IndexChange` holds the table, both indexes and a readable `Difference`. `orm.IntrospectIndexes` returns the live side of the index comparison — each index's name, ordered columns, uniqueness, predicate, and whether it backs a `UNIQUE` constraint. Type-change detection canonicalizes both the model's type and the live catalog type before comparing, so cross-dialect spelling differences (`BIGSERIAL` vs `bigint`, `VARCHAR(255)` vs `varchar`, `TINYINT(1)` vs `tinyint`) don't register as spurious changes. Width and precision are ignored (`VARCHAR(100)` vs `VARCHAR(255)` is no change, and neither is a `LONGBLOB` column for a `[]byte` field with a `size:`), except on MySQL, where a time column's fractional-seconds precision and the `BLOB` size are part of the type: a `DATETIME` or `BLOB` column for a field that `AutoMigrate` creates as `DATETIME(6)` or `LONGBLOB` is reported in `Changed` (see [column types](../reference/dialects.md#times)). It is deliberately conservative: when a type can't be canonicalized confidently it reports *no* change, because a missed change is a harmless reviewable no-op while a false one churns migrations.

Expect entries in `Changed` for a table another tool created: that tool may pick a different type for the same Go field. On MySQL, for example, a `datetime(3)` column is reported against the model's `DATETIME(6)`, and on Postgres a `varchar(100)` one against `TEXT`. An `INT` column of a `uint32` field, which holds only the lower half of its values, is reported against `BIGINT`; an `int unsigned` one holds them all and isn't. A `bigint` column of a field that declares `type:bigint unsigned` is reported for the same reason. They are differences to review, not faults. `AutoMigrate` leaves these columns alone, and reads and writes work as before within the live type's limits. To make the model agree with the table, name the live type in the tag (`type:datetime(3)`); to change the table, uncomment the `ALTER` that `GenerateMigration` writes. The type of a key and of the columns that refer to it change together: MySQL and SQL Server refuse the `ALTER` while a foreign key joins them, so drop the constraint first and add it again after.

## Generating a reviewable migration

`orm.GenerateMigration[T]` computes the diff and returns up/down SQL as strings. It does **not** execute anything — that is the whole point. The table has to exist: for a new one `GenerateMigration` is an error, and `AutoMigrate` or a `CREATE TABLE` of your own makes it. Added columns become `ADD COLUMN` / `DROP COLUMN`; removed columns become a *commented* destructive `DROP`, and a type change becomes a *commented* dialect-specific `ALTER ... TYPE` (a manual-rebuild note on SQLite, which can't retype a column in place). That statement changes the type and nothing else: where the server would reset the rest of the column's definition, it repeats what the live column has. On MySQL and MariaDB that is everything (`NOT NULL`, the default, `ON UPDATE`, `AUTO_INCREMENT`, the comment, the character set and collation, a generated expression), read from `SHOW CREATE TABLE`, on SQL Server `NOT NULL`, the collation and the default, whose constraint is dropped and added again around the change, and on Postgres the collation. Where Postgres refuses to convert the values by itself, from text to another type, or between numbers and booleans, the statement has a `USING` that says how and converts the default with it: a number is true unless it is 0. SQL Server refuses to change the type of a column that an index holds, except to lengthen a text or binary column, so drop such an index before the change and create it again after. On SQL Server a column with a default is dropped together with that default, a constraint of its own. So the up script is safe to run as-is and you opt in to the destructive parts by uncommenting after review. Text from the live catalog that goes into a comment (a column name, a type, a predicate) has its line breaks and control characters written as escapes, so it can't end the comment. On SQL Server a type change drops the column's default first and adds it again after, so run the script in a transaction, as the [migration runner](#transactional-steps) does: otherwise a type change that the server refuses leaves the column without its default.

Index changes follow the added columns and the type changes, and the columns to drop come last, after the indexes that hold them. An added index becomes `CREATE INDEX` (down: `DROP INDEX`). A superseded index becomes `DROP INDEX` of the live index followed by `CREATE INDEX` of the model's (on MySQL one `ALTER TABLE … DROP INDEX …, ADD INDEX …`), and the down script drops the model's index and recreates the live one as it was: its columns, each in its direction (`DESC`) and NULL order, its uniqueness, its predicate, and what only the database declares, such as a collation, a prefix length or `INCLUDE` columns. When a foreign key needs the live index, the index has a property that can't be restored, or it is a unique index with `NULLS NOT DISTINCT` or an undeclared prefix length, the replacement is commented out behind a note that names the foreign key or the property. A live index no model index matches becomes a *commented* destructive `DROP INDEX`, like a removed column, with a commented restore statement in the down script. An index backing a `UNIQUE` table constraint is dropped and restored through `ALTER TABLE ... DROP/ADD CONSTRAINT` on Postgres and SQL Server; SQLite can't remove such a constraint in place, so that step is a commented rebuild note. The down script lists its statements in reverse order of the up script.

```sql
-- up: a leftover single-column index replaced by the model's composite one
DROP INDEX "idx_cv_file";
CREATE INDEX "idx_cv_file" ON "config_version" ("file_type", "file_name");
```

```go
up, down, err := orm.GenerateMigration[User](ctx, sess)
if err != nil {
	return err
}
fmt.Println(up)   // "ALTER TABLE \"users\" ADD COLUMN ...;" plus commented drops
fmt.Println(down) // the reverse
```

To feed this output to the runner, write it as a migration pair (see [the bridge](#bridging-generated-sql-to-the-runner) below).

## The migration runner

`liteorm.org/migrate` is a thin, driver-free runner. It applies ordered SQL migrations against any `liteorm.Session`, tracking state in a single-row `(version, dirty)` ledger table created dialect-aware so it works across every backend. It does not generate DDL — it runs the SQL you (or `GenerateMigration`) wrote. On SQLite, Postgres, and SQL Server each step runs in its own transaction, so a failing step leaves nothing half-applied (see [transactional steps](#transactional-steps)).

A migration is a versioned step. A `Down` with no statements (empty, or only comments) marks the step irreversible.

```go
import "liteorm.org/migrate"

migs := []migrate.Migration{
	{Version: 1, Name: "create_users", Up: "CREATE TABLE users (...);", Down: "DROP TABLE users;"},
	{Version: 2, Name: "add_email", Up: "ALTER TABLE users ADD COLUMN email TEXT;", Down: "ALTER TABLE users DROP COLUMN email;"},
}
```

### Loading migrations from disk

`migrate.Load` reads migrations from the root of any `fs.FS` (for example an `embed.FS` subtree) and auto-detects three on-disk formats, so adopters keep their existing history:

- golang-migrate split files — `NNN_name.up.sql` and `NNN_name.down.sql`
- goose- or sql-migrate-annotated single files — `-- +goose Up` / `-- +goose Down` (or `-- +migrate Up` / `-- +migrate Down`)
- plain numbered single files — `NNN_name.sql` (up-only)

Each version is defined once. Two files for one direction of a version (two up files, or `001_a.sql` and `1_b.sql`, which parse to the same version), a single file and a split pair at one version, or an up/down pair whose names differ make `Load` return an error naming both files. A `.down.sql` file with no `.up.sql` file of its version is an error naming it too: loaded alone it would record its version as applied with nothing run, and a later `Rollback` would run its statements. A down file or `-- +goose Down` section that holds only comments and blank lines loads as an empty `Down`, so the step is irreversible.

A file can also opt its step out of the per-step transaction; see [steps that can't run in a transaction](#steps-that-cant-run-in-a-transaction) for the directive and the goose and sql-migrate equivalents `Load` honors.

```go
import (
	"embed"
	"io/fs"

	"liteorm.org/migrate"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

sub, _ := fs.Sub(migrationsFS, "migrations")
migs, err := migrate.Load(sub)
```

### Applying and rolling back

Construct a `Migrator` bound to a session, then drive it:

```go
m := migrate.New(sess) // or migrate.New(sess, migrate.WithLedgerTable("my_ledger"))

n, err := m.Up(ctx, migs)            // apply every pending migration; n = how many ran
n, err = m.UpTo(ctx, migs, 5)        // apply up to and including version 5
n, err = m.Rollback(ctx, migs)       // roll back the most recent step (one); n = 1, or 0 if none
n, err = m.DownTo(ctx, migs, 2)      // roll back everything above version 2; n = how many

ver, dirty, err := m.Version(ctx)    // current version and dirty flag
statuses, err := m.Status(ctx, migs) // []Status{Version, Name, Applied}
```

`Up` and `UpTo` skip already-applied versions and run pending ones in version order. `Rollback` requires a `Down` script with at least one statement: an irreversible step (an empty `Down`, or one holding only comments) is refused with an error, and the ledger stays at that step. `DownTo` stops at the first irreversible step the same way.

When a step fails, the error names it — by its file when it came from `Load`, as in `migrate: 000002_seed.up.sql: …`, otherwise by its version and name — and wraps the database's error, so `errors.Is(err, liteorm.ErrUnique)` or `errors.As` with your driver's error type still works.

### Versions below the ledger

The ledger records one version, the last step applied, not the set of steps that ran. `Up` runs the migrations numbered above it, so a migration numbered below the applied version is never run. That happens when two branches each add a migration, say 5 and 6, and 6 is deployed before 5 is merged. Nothing tells such a migration apart from one that ran: `Status` reports it `Applied` (its version is at or below the ledger's), and a `Rollback` that steps back past it records its version without its up step ever having run. Number each new migration above every version a database may already have applied (a timestamp version, `20261221093000_add_email.up.sql`, keeps branches apart), and renumber a merged migration that falls below the deployed version before it ships.

### Versions above the list

When the ledger is at a version above every migration in the list, `Up` and `UpTo` return an error that matches `migrate.ErrDatabaseAhead` and names both versions, and run nothing. A newer version of the program has migrated the database, or migration files are missing from the list; an empty list on a migrated database is the same error. A program whose older version may start on such a database, as in a rolling update, passes `migrate.WithNewerVersionAllowed()`, and `Up` then returns 0; see [rolling updates](deploying-migrations.md#rolling-updates-old-and-new-program-on-one-database). Only the versions are compared, so early migrations can be taken off the list once every database has run them. To undo the first one that is left, call `DownTo` with the version of the last one taken off, which the ledger then records; `Rollback` can't know that version and records 0, and a program with the full list would run its migrations again from the first. `Rollback`, and a `DownTo` that would have to undo such a version, return an error with or without the option, because the list lacks its `Down`. `Status` lists the migrations of the list alone; compare the last with `m.Version(ctx)` to see whether the database is ahead.

### Transactional steps

On a backend whose DDL is transactional — SQLite, Postgres, and SQL Server — and a `Migrator` built on a `*liteorm.DB`, every step runs in its own transaction: the step's statements and its ledger update commit together. If any statement fails, the whole step rolls back. None of its statements stay applied, the ledger stays clean at the previous version, and `Up` returns the error with the steps before it still committed. Fix the migration and run `Up` again; there is nothing to repair by hand.

The same transaction makes concurrent runners safe. When several processes boot against one database and all call `Up`, each step's transaction takes the ledger's write lock before it reads the version, so the runners queue on it and a runner that finds the step already applied by another simply skips it. Every version is applied exactly once and no runner sees another's step half-done. Creating the ledger on a fresh database is race-free too, and a ledger table left without its row (a crash between creating and seeding it) is seeded on the next run.

A runner queued behind another runner's long step can outwait the database's lock timeout (SQLite's `busy_timeout`, five seconds by default). It then retries the step, which is safe because each attempt re-reads the ledger and skips a step that was applied meanwhile. The default allows 50 attempts with a backoff growing to 250ms; for steps that hold the lock for minutes, raise it with `migrate.WithRetryPolicy(liteorm.RetryPolicy{...})`.

MySQL commits implicitly on DDL, so it cannot roll a step back. On MySQL each step keeps the [dirty-flag protocol](#the-dirty-flag-and-recovery) instead, and concurrent runners don't wait for one another: run migrations from a single deploy step there. Of several that start together one runs the step, and the others return a `*migrate.DirtyError` until it is done. The same goes for a [no-transaction step](#steps-that-cant-run-in-a-transaction) on every backend.

### Steps that can't run in a transaction

Some statements must not run inside a transaction: Postgres `CREATE INDEX CONCURRENTLY` refuses to, and SQLite's `PRAGMA foreign_keys` is silently ignored inside one. Mark such a step with a header line among the leading comment lines of its file, before the first statement:

```sql
-- liteorm:no-transaction
CREATE INDEX CONCURRENTLY idx_users_email ON users (email);
```

Comment lines and `/* … */` block comments may come before it. In a split `.up.sql` / `.down.sql` file the directive covers that direction only. In a single annotated file it covers both directions when it comes before the first `-- +goose Up` / `-- +migrate Up` marker, or one direction when it sits at the top of that section. SQL placed before the first marker would never run, so, as in goose, `Load` reports it as an error.

Directives are strict, so a typo can't silently drop the opt-out. `Load` fails on a directive placed after a statement, and on any `-- liteorm:` line that isn't exactly `-- liteorm:no-transaction` (matched case-insensitively). That includes the code generator's `-- liteorm:arg` and `-- liteorm:result` directives, which have no meaning in a migration file. A `-- liteorm:` line that seems to sit inside a string or a dollar-quoted body may be data, so an unknown directive there is not an error; the real directive still counts. Text may follow the directive only as a comment, after whitespace and `--`:

```sql
-- liteorm:no-transaction -- builds the index without locking writes
```

`Load` also honors the opt-outs of the formats it reads, so existing files keep working. It reads goose and sql-migrate annotations more leniently than goose does: `--+goose` and `-- +goose` alike, any whitespace between words, any case. Like goose, it reads them line by line: a marker at the start of a line is a marker whatever comes before it, so a string `Load` can't read (a MySQL `'it\'s'`, a Postgres `E'it\'s'`, a MySQL `# comment`) never hides the `Down` section. The flip side, also as in goose: a marker line inside a multi-line string or a `$$` body is still a marker.

| Format | Opt-out | Covers |
| --- | --- | --- |
| LiteORM | `-- liteorm:no-transaction` | the file, or the section it heads |
| goose | `-- +goose NO TRANSACTION` | both directions of the file |
| sql-migrate | `-- +migrate Up notransaction` / `-- +migrate Down notransaction` | that direction |

Migrations built in Go set the same flags directly:

```go
migrate.Migration{Version: 7, Name: "email_idx", Up: "CREATE INDEX CONCURRENTLY ...", UpNoTx: true, Down: "DROP INDEX ...", DownNoTx: true}
```

A no-transaction step runs its statements directly under the dirty-flag protocol described below, so keep each such step to the one statement that needs it: there is then little to leave half-done.

A migration file that issues its own transaction control (`BEGIN`, `START TRANSACTION`, `COMMIT`, `END`, `ROLLBACK`), or sets `PRAGMA foreign_keys`, needs the no-transaction directive, because every other step runs in a transaction. The runner refuses such a step without it, before running any step, with an error naming the file and the directive. This matters most for the standard SQLite table rebuild: inside a transaction `PRAGMA foreign_keys=OFF` is silently ignored, so dropping the old table would delete every child row through `ON DELETE CASCADE`. Reading the pragma (a bare `PRAGMA foreign_keys`) is harmless and allowed, and so are savepoints (`SAVEPOINT`, `RELEASE`, `ROLLBACK TO`), which nest inside the step's transaction.

A no-transaction step runs all its statements on one connection. SQLite pragmas such as `foreign_keys` are per connection, so this is what lets the `OFF` reach the `DROP TABLE` after it: on a `*liteorm.DB` the runner pins one connection of the pool for the step, through the `liteorm.ConnPinner` capability that every bundled backend implements. A custom backend without it can't guarantee that, so the runner refuses a no-transaction step containing a connection-scoped statement (`PRAGMA`, `ATTACH`, `DETACH`, `SET`, `USE`, transaction control) instead of running it across pooled connections. A table rebuild therefore needs nothing more than the directive:

```sql
-- liteorm:no-transaction
PRAGMA foreign_keys=OFF;
CREATE TABLE parent_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT);
INSERT INTO parent_new (id, name) SELECT id, name FROM parent;
DROP TABLE parent;
ALTER TABLE parent_new RENAME TO parent;
PRAGMA foreign_keys=ON;
```

The last line matters. After a step that succeeds, its connection goes back to the pool with whatever the step set on it, and whichever statement gets that connection next runs with foreign keys off. A step that fails may never reach that line, so the runner closes its connection instead, and the pool opens a new one with the settings it was configured with.

SQLite drops an in-memory database together with its last connection. That doesn't concern `sqlite.Open(ctx, ":memory:")`, whose database lives as long as the handle. A database shared with `mode=memory&cache=shared`, or a `:memory:` pool of your own behind `sqlite.WrapDB`, could be lost, so there the runner keeps the connection, and the error says that its settings are still on it. Close the handle and open it again, or undo them.

On a remote [quicSQL](quicsql.md) session no connection of the server belongs to the step, so an `OFF` that is a statement of its own would miss the `DROP TABLE` after it. The runner refuses a step that turns foreign keys off or begins a transaction that way, before any step runs, with an error that matches `liteorm.ErrUnsupported`; the ledger stays clean. Put the statements between [`StatementBegin` and `StatementEnd`](#how-a-step-is-split-into-statements), as the [quicSQL guide](quicsql.md) shows: the block is sent as one text, which the server runs on one connection.

### How a step is split into statements

The runner executes a step one statement at a time, splitting the body on top-level `;`. Semicolons inside strings, quoted identifiers, comments and Postgres dollar-quoted bodies don't split. The body is read with the session dialect's lexing: `#` starts a line comment on MySQL (on Postgres it is an operator), block comments nest on Postgres and SQL Server, and `[name]` is a quoted identifier on SQLite and SQL Server only, so a Postgres array subscript such as `(ARRAY['a]'])[1]` reads as written. Each statement is sent with the block comments inside it, so an optimizer hint (`SELECT /*+ INDEX(t i) */ …`) reaches the server, and a MySQL executable comment (`/*!40101 SET NAMES utf8mb4 */;`, as `mysqldump` writes them) is SQL that runs, even as a statement of its own. MariaDB's own form (`/*M!100100 … */`) runs on MariaDB and is an ordinary comment on MySQL. Line comments, and comments between statements, are dropped. On MySQL and MariaDB `--` starts a comment only before a space, so `x--1` runs as `x - -1`; `--note` is still read as a comment, unless it follows an operand without a space. A quote inside a string is read as a doubled `''`, and inside a Postgres escape string (`E'…'`) also as `\'`. On MySQL and MariaDB a backslash escapes the character after it in every `'…'` and `"…"` string, so `'it\'s; ok'` is one string, unless the session's `sql_mode` has `NO_BACKSLASH_ESCAPES`, which `mysql.Open` detects; there `'C:\'` ends at its second quote. A doubled quote reads the same under either mode. Neither do those inside the `BEGIN … END` body of a `CREATE TRIGGER`, `CREATE PROCEDURE` or `CREATE FUNCTION` statement (also with `OR REPLACE`, `OR ALTER`, `TEMP` or a MySQL `DEFINER` clause), so a SQLite trigger applies as written, inside the step's transaction:

```sql
CREATE TRIGGER users_audit AFTER UPDATE ON users BEGIN
  INSERT INTO audit (user_id, at) VALUES (NEW.id, CURRENT_TIMESTAMP);
END;
```

Inside such a body, `END IF`, `END LOOP`, `END WHILE`, `END REPEAT` and `END CASE` close only their own construct, and a `BEGIN TRAN` / `BEGIN TRANSACTION` / `BEGIN DISTRIBUTED TRANSACTION` / `BEGIN WORK` (or SQL Server's `BEGIN DIALOG` / `BEGIN CONVERSATION`) is a statement, not a block.

For a statement the splitter doesn't recognize as one, mark it the goose way; the lines between the markers run as one statement (sql-migrate's `-- +migrate StatementBegin` / `StatementEnd` work the same):

```sql
-- +goose StatementBegin
...
-- +goose StatementEnd
```

On SQL Server a line holding only `GO` (in any case, outside strings and comments) separates batches, as `sqlcmd` and SSMS read a script. A body with `GO` lines runs batch by batch, each batch sent whole, so a `CREATE PROCEDURE … AS` body or a variable declared earlier in the batch stays together:

```sql
CREATE PROCEDURE archive_old AS
  SET NOCOUNT ON;
  DELETE FROM events WHERE at < DATEADD(year, -1, SYSUTCDATETIME());
GO
DECLARE @n int = 30;
UPDATE settings SET retention_days = @n;
GO
```

`GO` with a repeat count (`GO 5`) is not a separator; it reaches the server as SQL and fails there.

The block (or batch) runs verbatim, but the runner still looks at each statement inside it before running the step, so a table rebuild or a `BEGIN` … `COMMIT` hidden in a block is refused like any other. The transaction-control checks stop at the block's first `CREATE TRIGGER`, `CREATE PROCEDURE` or `CREATE FUNCTION` whose body the splitter could misread (a `BEGIN … END` body, or a SQL Server `AS` body), since that body may begin and commit transactions of its own, which run only when it fires or is called. A Postgres function with a `$$` or quoted body doesn't stop them, and neither does an `AS` inside parentheses (a cast in a signature or a trigger's `WHEN` condition). The `PRAGMA foreign_keys` check covers every statement of every step, inside a block or not, and doesn't rely on finding where a body ends, so a trigger whose body the splitter misreads (one using a column named `begin`, say) can't hide a table rebuild after it. A `StatementBegin` without its `StatementEnd` is a `Load` error, as in goose.

### Running inside your own transaction

A `Migrator` built on a `*liteorm.Tx` is supported: it runs every step inline in that transaction and never commits or rolls back itself. You own the outcome. Commit to apply the run, or roll back (for example when `Up` returned an error) to leave the schema and the ledger exactly as they were, including a ledger table the run created. This is how to apply migrations atomically together with other work, such as seeding data:

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
	if _, err := migrate.New(tx).Up(ctx, migs); err != nil {
		return err // rolls back every step of this run
	}
	return seed(ctx, tx)
})
```

Only meaningful on a transactional-DDL backend; MySQL commits each DDL statement regardless. There the connection also keeps what a step has set when the step fails: after a `SET foreign_key_checks = 0` in its script, later writes on that connection of the pool aren't checked. A `Migrator` on the `*liteorm.DB` closes the connection of a failed step, so use that on MySQL and MariaDB. Serializing concurrent runners is your transaction's concern in this mode. A no-transaction step can't be honored inside your transaction, so `Up`, `UpTo`, `Rollback` and `DownTo` return an error before running anything when the run includes one; apply such steps with a `Migrator` on the `*liteorm.DB`.

### The dirty flag and recovery

A step that runs outside a transaction — a no-transaction step, or any step on MySQL — follows the dirty-flag protocol: the ledger is marked dirty at that version before the statements run and cleared after they all succeed. If such a step fails part-way — a statement errors, the process is killed mid-run — the ledger is left **dirty** at that version, and the next `Up`, `UpTo`, `Rollback` or `DownTo` refuses with a `*migrate.DirtyError` rather than layering more changes onto an unknown state.

Recovery is deliberate and manual, because only you know what the half-applied migration actually did to the database:

```go
n, err := m.Up(ctx, migs)

var de *migrate.DirtyError
if errors.As(err, &de) {
	// The database is in an unknown state at de.Version.
	// 1. Inspect it. Decide whether that migration is effectively applied or not.
	// 2. Fix the schema by hand so it matches one clean version.
	// 3. Declare that version — this clears the dirty flag:
	if err := m.Force(ctx, de.Version); err != nil { // or the previous version
		return err
	}
	// Up can proceed again.
}
```

`Force` sets the version and clears the dirty flag without running any SQL — it records "the database is at version N". Point it at `de.Version` if you finished the migration's work by hand, or at the previous version if you undid it. A down step that fails leaves the ledger dirty at the version it was undoing, so the same holds there: `de.Version` if everything its up script made is there, the previous version if you finished the down script. To check the ledger without changing anything, `m.Version(ctx)` returns the current version and dirty flag, and `m.Status(ctx, migs)` reports which migrations the ledger has reached (see [versions below the ledger](#versions-below-the-ledger)).

A ledger whose `dirty` column holds something that isn't a boolean (`NULL`, or text a tool or a person wrote there) stops the run with an error quoting the value, since reading it as clean could run migrations on a half-changed schema. `Force` repairs it the same way.

## Migrations in Go

Some migrations need more than SQL: a call of `orm.AutoMigrate`, rows rewritten through a model, a look at what the database has. Write those as Go functions and run them with a `GoMigrator`:

```go
var migrations = []migrate.GoMigration{
	{Name: "202601021504_users", Up: func(ctx context.Context, db liteorm.Transactor) error {
		return orm.AutoMigrate[User](ctx, db)
	}},
	{Name: "202602031200_trim_names", Up: func(ctx context.Context, db liteorm.Transactor) error {
		users := orm.NewRepo[User](db)
		return users.FindInBatches(ctx, 500, func(batch []User) error {
			for i := range batch {
				batch[i].Name = strings.TrimSpace(batch[i].Name)
				if err := users.UpdateOnly(ctx, &batch[i], "name"); err != nil {
					return err
				}
			}
			return nil
		})
	}},
}

ran, err := migrate.NewGoMigrator(db).Up(ctx, migrations) // the names of those that ran now
```

A Go migration has a name, not a version. The names that ran are kept in a history, the table `go_migrations` with one column `name`, and `Up` runs those of the list that the history lacks, in the order of the list. One that a merge adds in the middle runs too. Don't change the name of a migration that is out, and don't let its function use a model that goes on changing: declare a struct of its own beside it, with the columns the table had then.

This runner and the one for SQL files keep separate records and don't know of each other. An app can use both, but nothing orders the migrations of one among those of the other. There is no way back: write a new migration that undoes the old.

### What a Go migration runs in

On SQLite, Postgres and SQL Server a Go migration runs in a transaction, and its name goes into the history in the same transaction. When the function returns an error, or the process dies, nothing of it is left and the next `Up` runs it again. The function gets the transaction as a [`liteorm.Transactor`](transactions.md): models, `AutoMigrate`, `CreateIfAbsent`, `QueryRow` and nested transactions all work on it. Use it for every statement. The `*liteorm.DB` outside takes another connection, which can't see the transaction's work and on SQLite can't write until it ends. After a deadlock or a lock timeout the function is called again, so what it does outside the database, such as writing a file, has to bear repeating.

`NoTx: true` runs the function outside a transaction, on one connection, for what a transaction refuses: `CREATE INDEX CONCURRENTLY` on Postgres, `PRAGMA foreign_keys` on SQLite. When the function succeeds, the connection goes back to the pool with whatever the function set on it, so turn `PRAGMA foreign_keys` on again before you return. When it fails, the connection is closed, [as with a no-transaction step](#steps-that-cant-run-in-a-transaction).

On a remote [quicSQL](quicsql.md) session the function has no connection of the server to itself. `PRAGMA foreign_keys=OFF`, `BEGIN` or `SAVEPOINT` as a statement of its own returns `liteorm.ErrUnsupported` there. The runner can't know that before it calls the function, so the migration is then [unfinished](#an-unfinished-migration), unlike a step of a migration file, which is refused beforehand. Send the statements that belong together as the text of one `Exec`.

MySQL and MariaDB commit at every `CREATE`, `ALTER` and `DROP`, so there **no Go migration runs in a transaction**, with or without `NoTx`. Put the statements that belong together into a `liteorm.Transaction(ctx, db, …)` inside the function, after the changes of the schema.

### An unfinished migration

A migration outside a transaction is in the history as `unfinished: <name>` while it runs. When its function returns an error or the process dies, that mark stays, and so does the work it had done. `Up` then runs nothing and returns a `*migrate.UnfinishedError` with the name, since only you can tell what is there:

```go
m := migrate.NewGoMigrator(db)

var unfinished *migrate.UnfinishedError
if _, err := m.Up(ctx, migrations); errors.As(err, &unfinished) {
	// Look at the database, then one of the two:
	err = m.Record(ctx, unfinished.Name) // its work is complete, or you completed it
	err = m.Forget(ctx, unfinished.Name) // you undid it, or it can run again as it is
}
```

An app whose functions can all run again after stopping anywhere, because they check what is there first, can call `Forget` and `Up` by itself.

### Several instances of the app

Instances that start together take turns: one runs a migration while the others wait, and then find it in the history. They wait until the context ends. On Postgres and SQL Server the lock ends with the transaction, and that of a `NoTx` migration, like every one on MySQL, belongs to a connection. [Behind a pooler](postgres.md#behind-a-connection-pooler) such as PgBouncer, which gives a connection of the server to others in between, a transaction on a second connection of the pool holds that lock, so a `NoTx` migration needs a pool of at least two there, and so does the pooler. LiteORM keeps Postgres from ending that transaction for being idle, but not the pooler: leave PgBouncer's `idle_transaction_timeout` off, or longer than the migration takes. If it ends the transaction early, a runner that waits gets an `UnfinishedError` although the migration still runs: don't `Forget` it before the first runner is done. SQLite has no lock that outlasts a transaction: there the others wait about ten seconds for a `NoTx` migration of another process, and then return an `UnfinishedError`.

### Status

`m.Status(ctx, migrations)` lists the migrations in order, each `migrate.StatePending`, `StateApplied` or `StateUnfinished`, and then the names that only the history has, as `StateUnknown`. It changes nothing, not even to make the table.

A name in the history that the list lacks is an error for `Up`, since a newer version of the app may have been at the database. Pass `migrate.WithUnknownNamesAllowed()` when old migrations have been taken off the list, or when an older version of the app has to start on the database of a newer one.

### A new database

With many migrations it is quicker to give a new database its schema in one go:

```go
m := migrate.NewGoMigrator(db, migrate.WithInitialSchema(migrate.GoMigration{
	Name: "initial_schema",
	Up: func(ctx context.Context, db liteorm.Transactor) error {
		return orm.AutoMigrateAll(ctx, db, []any{User{}, Post{}})
	},
}))
```

It runs when the database has no table, and the history then gets its name and those of all migrations in the list. A database that has tables and no history is taken to be older than the first migration, so every migration runs and the initial schema doesn't. When such a database already has the work of some, say so before the first `Up`, once: `m.Record(ctx, "202601021504_users")`.

### Taking over from gormigrate

`migrate.WithHistoryTable("migrations", "id")` goes on with the table gormigrate keeps under its default options; name the table and column of your `gormigrate.Options` if they differ. The names stay, so what ran isn't run again, and gormigrate reads what LiteORM adds: an older version of the app can still start on the database, unless it sets `ValidateUnknownMigrations`. Turn each `Migrate func(*gorm.DB) error` into an `Up`, and an `InitSchema` into `WithInitialSchema` with the name `SCHEMA_INIT`. What changes:

- gormigrate ignores a name it doesn't know unless `ValidateUnknownMigrations` is set; here it is an error unless allowed.
- gormigrate records a migration after its work, so one that a crash cut short runs again from the start. Here a transaction undoes it, or it is [unfinished](#an-unfinished-migration).
- `InitSchema` runs on any database without a history, one with tables too.
- `UseTransaction: true` puts the whole run into one transaction; here each migration has its own, and those before one that fails stay.

The same goes for an app with a runner of its own that keeps the names of its migrations in a table, also in one that holds other things, such as a table of keys and values: `WithHistoryTable` takes the table and the column of names, its other columns stay NULL or get their default, and `WithUnknownNamesAllowed` lets the other rows be. Take the app's own check and mark out of each function, since the runner writes the name. A function that returned without a mark, to be asked again at every start, now runs once; keep what has to run at every start out of the list.

## Using hand-written migrations with AutoMigrate

An application that runs `AutoMigrateAll` at startup and then its own SQL migrations through the runner has to mind the order when a migration changes what `AutoMigrate` looks at. `AutoMigrate` matches [existing indexes by definition](indexes-constraints.md#existing-indexes-are-matched-by-definition): while an old index stands in for a model's index, it creates nothing. So with "`AutoMigrateAll`, then a migration that drops the old index", the first start ends with neither index: the old one satisfied the model when `AutoMigrateAll` ran, the migration then dropped it, and no error says so. The model's index appears only at the next start.

Run `AutoMigrateAll` again when the runner applied something:

```go
models := []any{User{}, Post{}}
if err := orm.AutoMigrateAll(ctx, db, models); err != nil {
	return err
}
n, err := migrate.New(db).Up(ctx, migs)
if err != nil {
	return err
}
if n > 0 { // a migration may have dropped what satisfied a model
	if err := orm.AutoMigrateAll(ctx, db, models); err != nil {
		return err
	}
}
```

For replacing indexes, prefer not to write the drops by hand at all: a hand-written list has to name every index an older program may have created, and it can drop one the models still rely on. `orm.WithReplaceChangedIndexes()` replaces exactly the [changed indexes](#changed-indexes), in one step, and `orm.GenerateMigration[T]` writes the same drop and create as SQL to review.

## Bridging generated SQL to the runner

`migrate.WritePair` writes a golang-migrate-style pair into a directory:

```
<version>_<slug>.up.sql
<version>_<slug>.down.sql
```

The version is zero-padded, the slug is derived from the name, and the files are exactly the split format `Load` reads back. So a migration generated from a model diff drops straight into the runner an adopter already uses:

```go
up, down, _ := orm.GenerateMigration[User](ctx, sess)
upPath, downPath, err := migrate.WritePair("migrations", 3, "add user columns", up, down)
// later: migrate.Load(...) picks up the new pair
```

`WritePair` never overwrites a file: when either path exists it writes nothing and returns an error that names the file and matches `fs.ErrExist`. Pick the next free version, or delete the pair you mean to replace.

An empty `up` is an error; an empty `down` is written as a comment marking the step irreversible, which `Load` reads as an empty `Down`, so `Rollback` refuses the step.

## See also

- [Errors](errors.md) — normalized constraint errors you will hit while migrating.
- [Backends reference](../reference/backends.md) — how to open each backend.
- [Dialects reference](../reference/dialects.md) — per-dialect DDL and quoting differences.
- Full API: [`liteorm.org/migrate`](https://pkg.go.dev/liteorm.org/migrate) and [`liteorm.org/orm`](https://pkg.go.dev/liteorm.org/orm).
