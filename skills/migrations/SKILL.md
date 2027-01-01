---
name: migrations
description: Use when evolving a liteorm schema — AutoMigrate for additive changes, GenerateMigration/Diff for reviewable SQL, the migrate runner (Load/New/Up/Rollback), WritePair, or migrations written in Go (GoMigrator, also to take over from gormigrate).
---

# migrations

liteorm separates the two cases. Additive changes auto-apply; destructive ones become reviewable SQL you run through the migrate runner. The runner (`liteorm.org/migrate`) executes SQL but never generates DDL; the orm package generates DDL but only auto-applies additions.

## Two tracks

| Change | Tool |
| --- | --- |
| Add a table / column / index | `orm.AutoMigrate[T]` — applies immediately, never drops or alters types |
| Rename a model's table, keeping its data | declare the old name: `PreviousTableNames()` method or `orm.WithPreviousTableNames(...)` — `AutoMigrate` renames the old table |
| Drop / retype / anything destructive | `orm.GenerateMigration[T]` — returns reviewable up/down SQL, executes nothing |

## AutoMigrate (additive)

```go
_ = orm.AutoMigrate[User](ctx, sess)
_ = orm.AutoMigrate[Order](ctx, sess, orm.WithForeignKeys()) // opt-in FK constraints
_ = orm.AutoMigrateAll(ctx, sess, []any{User{}, Order{}, Item{}}, orm.WithForeignKeys()) // a set, in order; options apply to every model
```

Creates a missing table (plus its indexes and m2m junctions) or `ADD COLUMN`s for fields the model gained; the rows that exist hold the field's `default:`, or NULL without one (a plain field then can't read them). An added column gets its `check:`, and its `notnull` when it has a `default:` other than `null` (without one it is nullable). A new column with a foreign key constraint gets the live type of the key it refers to (`INT`, `UUID`), whatever the model says; a `type:` on the field wins. Also syncs **indexes** additively: an `index`/`unique` tag added to an existing model's field is created on the next migrate (a removed tag is reviewable, never an auto `DROP INDEX`). Live indexes are matched **by definition** (ordered columns + uniqueness + predicate + direction, and on Postgres the NULL order), not by name, so an equivalent index under another name — including one backing a `UNIQUE` constraint — is adopted, not duplicated. Each live index is claimed at most once, order-independently: same-name exact matches, then exact matches under another name (a live index named after another model index stays reserved for it until that one has matched elsewhere), then supersedes; nothing is ever created under a name a live index holds (that live index is reported as superseded instead), and an index the model declares is never reported as superseded. A live index the model supersedes (same columns/uniqueness but a different predicate, direction or NULL order, or the model index's name with a different definition) is left alone, nothing is created over it, a warning is logged, and `Diff` reports it (see **Changed indexes**); a live index no model index matches is reported in `RemovedIndexes` (not foreign-key-leading non-unique or expression indexes). Expression indexes match by name only. A live index of another kind than plain `CREATE INDEX` builds (Postgres non-`btree`: hash, GiST, GIN, BRIN; MySQL/MariaDB `FULLTEXT`/`SPATIAL`/`VECTOR`, but a `MEMORY` table's hash index counts as plain; SQL Server columnstore, XML, spatial, hash; a keyless one's `IndexInfo.Columns` = the columns it covers) never matches a model index: one over its columns is created beside it, and it is reported in `RemovedIndexes` (even leading with a foreign-key column), or in `ChangedIndexes` under a model index's name: then the model index is not created (the name is taken), a warning is logged every run, and `WithReplaceChangedIndexes` refuses it; rename one of them. A `softdelete` model also gets a plain index on its soft-delete column (an index build at startup for existing tables lacking one). Iterates the model, never the DB, so it can never drop.

**Changed indexes.** A superseded live index keeps enforcing its own rule (e.g. a full unique index on a `softdelete` model: a soft-deleted value can't be reused). On Postgres the model's index columns that can hold NULL (pointer, slice, map, `sql.Null*`/Scanner, without `notnull`) are `NULLS FIRST`, so `query.Asc`/`Desc` read the index; an existing index there without it (hand-made, gorm's, a `UNIQUE` constraint's), or with it on a `notnull` column, is a changed index: correct, but unused by typed ordering until replaced; to keep it, add `:nullslast` (or `:nullsfirst`) to the model's index option. A direction other than the model's (`index:name:2:desc`, `index::desc`; gorm `sort:desc`; default ascending) is a changed index on every backend. A live index with another prefix length than the model declares (`:length=<n>`, gorm `length:n`; MySQL/MariaDB) is a changed index. A **unique** live index with a prefix length the model doesn't declare, or `NULLS NOT DISTINCT` (Postgres) is one too, and always stays: it refuses other rows than the model's. Other properties a model can't declare (collation, operator class, undeclared prefix length of a non-unique index, `INCLUDE`, clustering) are not compared and not reported. `AutoMigrate` returns nil and logs one line per index, a warning, or `Info` where only the NULL order differs (`table`, `live_index`, `model_index`, `difference`, and `kept`: why it stays even with the option below; `IndexChange.Kept`). Options, for `AutoMigrate` and `AutoMigrateAll`:

- `orm.WithReplaceChangedIndexes()` drops the live index and creates the model's, all or nothing (a transaction; one `ALTER TABLE` on MySQL): if live rows break the model's index, the error is returned and the old index stays. Off by default. Still left and reported: a `UNIQUE` table constraint on SQLite (can't be dropped in place) and a unique index with an undeclared prefix length or `NULLS NOT DISTINCT` (`GenerateMigration` writes its replacement commented out). An index (or `UNIQUE` constraint) that is the only one serving a foreign key that references the table (on MySQL/MariaDB also the table's own foreign key, which needs an index starting with its columns), when the model's index can't take over → error naming the index and the foreign key, before that table changes; `GenerateMigration` writes that replacement commented out. Fix: keep the live definition in the model, or drop the foreign key in a migration first (it can't come back onto a partial/live-rows index; reference the primary key). The same refusal, naming the property, applies to an index the down script couldn't restore: Postgres non-`btree` access method, exclusion constraint, `REPLICA IDENTITY`/`CLUSTER` setting; MySQL `FULLTEXT`/`SPATIAL`/`VECTOR`; SQL Server columnstore and other special types, `IGNORE_DUP_KEY`, fill factor, compression, non-default filegroup; a predicate with a comment in it. Replace those by hand. Everything else (`INCLUDE`, collation, operator class, prefix length, `NULLS NOT DISTINCT`, clustering, direction, predicate) is restored by the down script.
- MySQL with `restrict_fk_on_non_standard_key` on (the default) refuses **any** change of a table that a foreign key references by columns without a unique index over exactly them. `AutoMigrate` returns an error naming the foreign key before it changes the table. Fix: create that unique index, drop the foreign key, or turn the setting off. MariaDB is not affected.
- `orm.WithChangedIndexReport(func(c orm.IndexChange) { … })` is called for each one left in place, to alert or fail.

**With hand-written SQL migrations.** `AutoMigrateAll`, then a runner migration that drops an old index, ends with **neither** index: the old one satisfied the model while `AutoMigrateAll` ran. Prefer `WithReplaceChangedIndexes` or `GenerateMigration` to a hand-written drop list; if a migration drops indexes anyway, run `AutoMigrateAll` again after it:

```go
n, err := migrate.New(db).Up(ctx, migs)
if err == nil && n > 0 {
    err = orm.AutoMigrateAll(ctx, db, models)
}
```

**AutoMigrateAll options** apply to every model. `WithPreviousTableNames` is an error there (use the `PreviousTableNames` method), and so is a `WithLOB*` option when a model has no `orm.LOB` field of that name; both before anything changes.

**Concurrent starts are safe.** Changes are made under a database-wide lock after re-reading the catalog, so instances starting together make each change once; an up-to-date table takes no lock. Inside your own transaction on Postgres/SQL Server the lock lasts until it ends.

**NULLs in unique indexes.** Any number of NULL keys everywhere. On SQL Server a unique index over a nullable column (no `notnull`, not the pk, whatever the Go type) is filtered, `WHERE col IS NOT NULL`; SQL Server refuses a filtered index as a foreign-key target, so tag a referenced unique column `notnull`.

**Naming collisions abort before DDL**: if a field would be added as `tlsmode` while the table has `tls_mode` (or the reverse — native vs gorm naming of `TLSMode`), AutoMigrate errors naming the field and both columns and changes nothing on that table; GenerateMigration emits a `-- naming collision (not added)` comment. Fix with an explicit column name or `orm.UseNamingStrategy(orm.GormNaming)`.

**Foreign keys are opt-in** (off by default — relations ship as plain columns): `orm.WithForeignKeys()` emits a `FOREIGN KEY` for every belongs-to on a *newly created* table, or `orm:"constraint:fk"` opts in one relation of any kind (`constraint:-` keeps the option off it). `orm:"ondelete:cascade,onupdate:cascade"` (also `set null`, `set default`, `restrict`, `no action`; gorm tag `constraint:OnDelete:CASCADE`) opts in with actions; SQL Server has no `restrict`, MySQL/MariaDB no `set default`, and SQL Server refuses two cascading paths to one table: errors when the table is created. MySQL/MariaDB refuse a key change that `onupdate` would carry to rows of the same table, and cascades deeper than 15 levels. **MySQL 9 and later need the server option `innodb_native_foreign_keys=ON`** (off by default) for two schemas: a table with two foreign keys to one parent, the first `ondelete:cascade`, that a third table refers to with an action (a delete can silently leave rows that refer to nothing; `AutoMigrate` logs a warning while the option is off), and a cascading tree of three levels that other tables refer to (error 6575). On a has-many/has-one the constraint is on the other table: migrate both with one `AutoMigrateAll` (referenced first) unless the other model has a belongs-to back; on an m2m it is on both join columns; on a polymorphic relation it is an error. The constraint has no name of its own (the database picks one), except under `orm.GormNaming`, where it gets gorm's: `fk_<table>_<field>` of the has-many/has-one side when there is one, else of the belongs-to; `fk_<join table>_<type>` twice for an m2m; or the name in a gorm tag (`constraint:fk_x,OnDelete:CASCADE`). Migrate the referenced table first. The referenced column has to be the whole primary key or have a unique index of its own over all rows (on a soft-delete model `uniqueindex::includedeleted`, not `unique`): anything else is an error. A constraint that an existing table lacks or has otherwise is left: `AutoMigrate` warns, `GenerateMigration` comments, `Diff` doesn't compare them. `orm.WithMissingForeignKeys()` adds the missing ones (all belongs-to with `WithForeignKeys()` too) after all tables, so any order and circles work, new tables included; matched by columns whatever the name; one with other actions stays, with the warning. The server checks the rows under a lock (writes blocked, on SQL Server reads too): bad rows give an error with table and columns matching `liteorm.ErrForeignKey`. On SQLite a missing one is an error matching `errors.ErrUnsupported` before any change: rebuild the table yourself, and pass the option on servers only. `orm.IntrospectAllForeignKeys(ctx, db)` returns the live ones by table: columns, actions and, but on SQLite, `Name`, to find the one a migration drops. Cascades run in the database: no hooks, and none on a soft delete (an `UPDATE`).

**Renamed table (adoption).** When a model's table name changes, `AutoMigrate` would create an empty table under the new name. Declare the old name and it renames the old table instead (rows, ids, autoincrement sequence, indexes and inbound FKs carry over, on all four backends):

```go
func (Snippet) PreviousTableNames() []string { return []string{"alb_snippets"} }
_ = orm.AutoMigrate[Snippet](ctx, sess, orm.WithPreviousTableNames("alb_snippets")) // or per call; merges with the method
```

Previous absent → nothing. Previous present, current absent → rename. Current present but empty → drop it, then rename. Current has rows → error (even if the previous table is empty; the message says which table holds rows and how to resolve it), never a merge. Several previous present → error. Only base tables in the connected schema count (not views, not other schemas); names compare ignoring case on SQLite/SQL Server. Checks fail before anything changes. On SQLite/Postgres/SQL Server the drops + renames run in one transaction that takes a write lock first (SQLite: database-wide, touching no table; Postgres/SQL Server: a lock that blocks all access (ACCESS EXCLUSIVE on Postgres, TABLOCKX on SQL Server) on each table involved, retried up to 3 times if the re-check needs a table that wasn't locked, then `orm.ErrAdoptionContended` with nothing changed; run AutoMigrate again later) and re-checks under the lock, so concurrent processes serialize and a failure rolls everything back; on MySQL (implicit DDL commit) concurrent `AutoMigrate` calls serialize on a named lock, but a partial failure stays applied and the rename commits a caller's open transaction. `AutoMigrateAll` (method only, not the option) applies all adoptions as one unit before creating any table, dropping empty current tables referencing-first (an FK from a table outside the adoption, or a cycle among them, still fails the DROP on Postgres/MySQL/SQL Server; the error names the referencing tables). Refused when `orm.LOB` store tables exist under the previous name (or an empty current table's name), when search sidecar tables do (drop them with `orm.DropSearchIndexes` on the model as declared under that name, adopt, re-provision, re-index with `search.Rebuild`), and for a polymorphic relation whose default type value would strand child rows (pin `polymorphicvalue:<old name>`). Once renamed, later runs are a no-op.

## Diff / GenerateMigration (reviewable)

```go
ch, _ := orm.Diff[User](ctx, sess)   // Changes{Added, Removed, Changed, AddedIndexes []Index, ChangedIndexes []IndexChange, RemovedIndexes []IndexInfo}; ch.Empty()

up, down, _ := orm.GenerateMigration[User](ctx, sess)
// up/down are SQL strings — NOT executed. Added cols become ADD/DROP;
// removed cols become a commented "-- destructive" DROP; a type change becomes a
// commented "-- reviewable type change" ALTER that keeps NOT NULL, the default, AUTO_INCREMENT,
// the collation … of the live column (a rebuild note on SQLite).
// Added indexes become CREATE/DROP INDEX; a superseded live index becomes
// DROP INDEX <live> + CREATE INDEX <model> (down restores the live one,
// DESC columns and NULL order included);
// an unmatched live index becomes a commented "-- destructive" DROP INDEX.
```

`ch.Changed` reports columns whose type the model changed. Detection canonicalizes both sides before comparing, so cross-dialect spellings (`BIGSERIAL`/`bigint`, `VARCHAR(255)`/`varchar`, `TINYINT(1)`/`tinyint`) don't false-positive (width/precision ignored, also a `LONGBLOB` column for a `[]byte` field with `size:n`, except MySQL time precision and BLOB size: an old `DATETIME`/`BLOB` column vs the model's `DATETIME(6)`/`LONGBLOB` is a change); an un-canonicalizable type reports *no* change (conservative — a missed change is a safe no-op, a false one churns migrations). A table another tool created usually lists some (`datetime(3)` vs `DATETIME(6)` on MySQL, `varchar(n)` vs `TEXT`): review them; `type:` in the tag makes the model agree. Type changes are never auto-applied. Index introspection: `orm.IntrospectIndexes(ctx, sess, table)` (`[]orm.IndexInfo`: name, ordered columns, unique, predicate, constraint-backed; all four built-in backends). A dialect without definition introspection falls back to name matching, and `IntrospectIndexes` then reports names alone.

You review the SQL, then either run it yourself or feed it into the runner via `WritePair`.

## The migrate runner (Load / New / Up / Rollback)

State lives in a single-row `(version, dirty)` ledger table (default `schema_migrations`), created dialect-aware.

On SQLite, Postgres, and SQL Server with `migrate.New(db)` on a `*liteorm.DB`, each step runs in its own transaction: statements and ledger update commit together, and a failure rolls the whole step back, leaving the ledger clean at the previous version. Concurrent runners (several replicas booting together) serialize on the ledger, so each version is applied exactly once; a runner that outwaits the lock timeout retries (tune with `migrate.WithRetryPolicy`). On MySQL, and for steps marked no-transaction, concurrent runners don't wait for one another: one runs the step, the others get a `*migrate.DirtyError` until it is done (run migrations from one deploy step), and a failed step leaves the ledger dirty: the next run refuses with `*migrate.DirtyError` until you fix the database by hand and `Force` the version it is at (no SQL runs).

```go
import (
    "embed"
    "liteorm.org/migrate"
)

//go:embed migrations/*.sql
var migFS embed.FS

migs, _ := migrate.Load(migFS)        // reads an fs.FS subtree
m := migrate.New(sess)                // also migrate.WithLedgerTable("name")
n, err := m.Up(ctx, migs)             // apply all pending, in version order
```

| Method | Does |
| --- | --- |
| `m.Up(ctx, migs)` | Apply every pending migration (returns count). An error when the ledger is above every version in `migs` (see the pitfall on rolling updates). |
| `m.UpTo(ctx, migs, target)` | Apply up to and including `target`. |
| `m.Rollback(ctx, migs)` | Roll back the most recent step, one only (returns 1, or 0 if none; errors if its down is empty). |
| `m.DownTo(ctx, migs, target)` | Roll back everything above `target` (returns count). Safe to repeat after an error, unlike `Rollback`, which would undo one step more if the first was done all the same. With early migrations taken off the list, pass the version of the last one taken off: the ledger records it, where `Rollback` of the first one left records 0. |
| `m.Status(ctx, migs)` | `[]Status{Version, Name, Applied}`; `Applied` means the ledger version is at or above it (see the pitfall on versions below the ledger). |
| `m.Version(ctx)` | `(version, dirty, err)`. |
| `m.Force(ctx, version)` | Set version + clear dirty (recovery). |

`migrate.Load` auto-detects three on-disk formats so adopters keep history:

- golang-migrate split: `NNN_name.up.sql` / `NNN_name.down.sql`
- goose / sql-migrate annotated single file: `-- +goose Up` / `-- +goose Down`
- plain numbered single file: `NNN_name.sql` (up-only)

### Steps that can't run in a transaction

Postgres `CREATE INDEX CONCURRENTLY` and SQLite `PRAGMA foreign_keys` (a silent no-op inside a transaction) need the step to opt out. Put the directive among the file's leading comment lines, before the first statement:

```sql
-- liteorm:no-transaction
CREATE INDEX CONCURRENTLY idx_users_email ON users (email);
```

In a split `.up.sql`/`.down.sql` file it covers that direction; in a single annotated file it covers both directions above the first section marker, or one direction at the top of that section. Comment lines and `/* … */` blocks may precede it. Directives are strict: `Load` errors on a directive after a statement and on any other `-- liteorm:` line (e.g. `-- liteorm:notransaction`); trailing text is allowed only as `-- liteorm:no-transaction -- comment`.

Without the directive, the runner refuses (before running anything, naming the file and the directive) a step that sets `PRAGMA foreign_keys` or issues its own `BEGIN`/`START TRANSACTION`/`COMMIT`/`END`/`ROLLBACK`. Reading the pragma and savepoints are fine. A SQLite table rebuild (`PRAGMA foreign_keys=OFF` … `=ON`) needs only the directive: a no-transaction step runs all its statements on one pinned connection (`liteorm.ConnPinner`, implemented by every bundled backend; a backend without it gets connection-scoped steps refused). End it with `=ON`: after a success the connection returns to the pool as the step left it. After a failure it is closed, so no setting leaks; only an in-memory SQLite database behind `WrapDB` or `cache=shared` keeps its connection (the error says so). On a remote quicSQL session a step with `PRAGMA foreign_keys=OFF` or `BEGIN` as a statement of its own is refused before any step runs (`liteorm.ErrUnsupported`, ledger clean): put the rebuild in one `StatementBegin` … `StatementEnd` block.

The splitter reads the session dialect's syntax: `#` line comments on MySQL, nested `/* */` on Postgres and SQL Server, `[name]` identifiers only on SQLite and SQL Server (Postgres `ARRAY[…][1]` is fine). Statements keep their inner block comments, so `/*+ hints */` reach the server and MySQL `/*!40101 … */` executable comments run, even alone (`/*M! … */` too on MariaDB; on MySQL it is a plain comment); line comments and comments between statements are dropped. On SQL Server a line holding only `GO` splits the body into batches, each sent whole (a `CREATE PROCEDURE … AS` body or a `DECLARE`d variable stays in its batch; `GO 5` is not a separator). Triggers, procedures and functions with a `BEGIN … END` body are kept as one statement and run inside the step's transaction. For anything else the splitter would cut, wrap it in `-- +goose StatementBegin` / `-- +goose StatementEnd` (an unmatched marker is a `Load` error); the block runs verbatim, but the refusal checks still see each statement in it (`PRAGMA foreign_keys` across the whole step, whatever the splitter makes of trigger bodies; transaction control only up to the first `CREATE TRIGGER/PROCEDURE/FUNCTION` with a `BEGIN … END` or T-SQL `AS` body — a `$$` or quoted body doesn't stop it, nor does a cast's `AS` inside parentheses). On MySQL/MariaDB a backslash escapes inside `'…'` and `"…"` (`'it\'s; ok'` stays one statement) unless the session's `sql_mode` has `NO_BACKSLASH_ESCAPES`, which `mysql.Open` detects (`dialect.FeatBackslashEscapes`); `'it''s'` reads the same under either mode. Markers are read line by line, as in goose: a string `Load` misreads (`'it\'s'`, `# comment`) never hides `-- +goose Down`, and a marker line inside a string or `$$` body is still a marker. SQL before the first `-- +goose Up` marker is a `Load` error, as are `-- liteorm:arg` / `-- liteorm:result` (codegen-only directives) in a migration file.

### Running inside your own transaction (supported)

`migrate.New(tx)` on a `*liteorm.Tx` runs every step inline; the caller commits or rolls back. A rollback leaves no trace, ledger included. Not on MySQL and MariaDB, which commit each DDL statement and where a failed step's `SET foreign_key_checks = 0` stays on the pooled connection: build the `Migrator` on the `*liteorm.DB` there, which closes the connection of a failed step. A run that includes a no-transaction step is refused in this mode.

```go
err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
    _, err := migrate.New(tx).Up(ctx, migs)
    return err
})
```

## Migrations in Go (GoMigrator)

For work that takes more than SQL. Known by name, kept in a history table (default `go_migrations`, column `name`), not in the version ledger; one added in the middle of the list runs too.

```go
migs := []migrate.GoMigration{
    {Name: "202601021504_users", Up: func(ctx context.Context, db liteorm.Transactor) error {
        return orm.AutoMigrate[User](ctx, db)
    }},
    {Name: "202602031200_index", NoTx: true, Up: createIndexConcurrently},
}
m := migrate.NewGoMigrator(db)      // a *liteorm.DB
ran, err := m.Up(ctx, migs)         // names that ran now
st, err := m.Status(ctx, migs)      // []GoStatus{Name, State}: StatePending, StateApplied, StateUnfinished, StateUnknown
```

- Options: `WithHistoryTable("migrations", "id")` goes on with gormigrate's history; `WithInitialSchema(migrate.GoMigration{…})` runs on a database without tables and records the whole list; `WithUnknownNamesAllowed()` lets the history hold names the list lacks, else an error.
- SQLite, Postgres, SQL Server: each runs in a transaction together with its history row. A failure or crash leaves nothing; the next `Up` runs it again. Use the `db` it is given for every statement, never the outer `*liteorm.DB`. It may be called twice (deadlock), so side effects outside the database must bear that.
- MySQL and MariaDB: never in a transaction (DDL commits). Wrap data changes in `liteorm.Transaction(ctx, db, …)` inside. The same goes for `NoTx: true` elsewhere. A `NoTx` function that sets `PRAGMA foreign_keys` must set it back before it returns nil: its connection returns to the pool as it left it. After an error the connection is closed. On a remote quicSQL session send the pragmas and the rebuild as the text of one `Exec`; alone they return `liteorm.ErrUnsupported`, and the migration is then unfinished.
- One that failed or died outside a transaction stays `unfinished`: `Up` returns `*migrate.UnfinishedError{Name}` until `m.Record(ctx, name)` (work complete) or `m.Forget(ctx, name)` (run it again).
- Instances that start together take turns. `Record` also seeds the history of a database that has the tables already.
- No down. Use a struct declared beside the migration, not the live model.

## WritePair: bridge generated SQL into the runner

`migrate.WritePair` writes a golang-migrate-style pair that `Load` reads back — so a generated diff drops straight into the runner an adopter already uses.

```go
up, down, _ := orm.GenerateMigration[User](ctx, sess)
upPath, downPath, err := migrate.WritePair("migrations", 2, "add user fields", up, down)
// → migrations/000002_add_user_fields.up.sql  and  .down.sql
```

Version is zero-padded to six digits; the name is slugified. It never overwrites: an existing file is an error naming it (matches `fs.ErrExist`), and nothing is written. An empty `up` is an error; an empty `down` is written as an irreversibility comment, which `Load` reads as an empty `Down`, so `Rollback` refuses the step rather than silently succeeding.

## Pitfalls

- AutoMigrate never alters or drops — a type change or column removal needs `GenerateMigration` + the runner.
- Changing `TableName()` (or the naming convention) without declaring the old name creates an empty table next to the data. Declare `PreviousTableNames()` / `WithPreviousTableNames`.
- A dirty ledger blocks all `Up`/`UpTo`/`Rollback`/`DownTo`: fix the DB by hand, then `Force` to the correct version. With transactional steps it only arises from a no-transaction step or on MySQL. A `dirty` value that is no boolean (e.g. `NULL`) is an error too; `Force` repairs it.
- A step's error names the step (`migrate: 000002_seed.up.sql: …`, or version and name for a Go-built migration) and wraps the driver error: `errors.Is(err, liteorm.ErrUnique)` / `errors.As` work.
- A migration file that issues its own `BEGIN`/`COMMIT`, or sets `PRAGMA foreign_keys`, needs `-- liteorm:no-transaction`; the runner refuses it otherwise.
- A migration whose down has no statements (missing, empty, or only comments) is irreversible; `Rollback` and `DownTo` error instead of skipping it.
- Two files defining one version (`001_a.up.sql` + `001_b.up.sql`, `001_a.sql` + `1_b.sql`, a single file next to a split pair, or an up/down pair with different names) are a `Load` error naming both files. A `.down.sql` with no `.up.sql` of its version is a `Load` error naming it.
- The ledger holds one version. A migration numbered below the applied version (branch B's `005` merged after branch A's `006` deployed) is never run, `Status` reports it `Applied`, and `Rollback` past it records its version without its up having run. Number migrations above anything deployed (timestamp versions keep branches apart); renumber a late merge before it ships.
- A ledger above every version in the list (a newer program migrated the database, or files are missing; an empty list counts) is an error for `Up` and `UpTo` that matches `migrate.ErrDatabaseAhead` (`errors.Is`); nothing runs. For rolling updates, where an old instance may restart after the new version migrated, pass `migrate.WithNewerVersionAllowed()`: `Up` returns 0. The *old* program needs it, so ship it before the update, and keep migrations backward-compatible. It covers neither a dirty ledger nor `Rollback`/`DownTo`, whose `Down` the old list lacks.

## Deeper

- Guides: [../../docs/guides/migrations.md](../../docs/guides/migrations.md) and [../../docs/guides/deploying-migrations.md](../../docs/guides/deploying-migrations.md)
- API: https://pkg.go.dev/liteorm.org/migrate and https://pkg.go.dev/liteorm.org/orm
