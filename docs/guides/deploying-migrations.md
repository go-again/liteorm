# Deploying migrations

Getting schema changes into production safely is a different problem from expressing them. The [migrations](migrations.md) guide covers how LiteORM produces DDL — `AutoMigrate` for additive sync, `GenerateMigration` for reviewable SQL, and the `liteorm.org/migrate` runner that applies it. This guide covers the operational half: which tool to trust in production, how to sequence a change so it doesn't break a running app, and how to recover when a migration fails part-way.

## AutoMigrate or the runner?

`orm.AutoMigrate` is convenient because it's implicit — it reads your model and brings the table into agreement, additively. That's exactly right in development and for low-risk additive rollouts. In production it has two limits worth naming: it applies whatever the current binary's models imply, with no artifact to review before it runs, and it only ever adds — it will never drop, retype, or rename a column, because those are the changes that can lose data. (The one exception is a table rename you declare on the model: it renames the old table, carrying the data over, and may first drop an *empty* table a previous run created under the new name; see [Renaming a model's table](migrations.md#renaming-a-models-table).) The reviewable `migrate` runner is the opposite: every change is a versioned SQL file you read, edit, and check into source control, applied in order and tracked in a ledger.

| I want… | Use |
| --- | --- |
| add a table or column in dev, fast | `orm.AutoMigrate` / `AutoMigrateAll` |
| a reviewed, versioned, ordered change in prod | the `migrate` runner |
| to drop / retype / rename a column | `orm.GenerateMigration` → review → runner |
| a change I can roll back | the runner (with a non-empty `Down`) |

A pragmatic split many teams settle on: let `AutoMigrate` own the purely additive rollout (a new nullable column, a new table) where reviewing a one-line `ADD COLUMN` buys little, and route everything destructive or ambiguous through the runner. The two connect cleanly — `orm.GenerateMigration[T]` diffs a model against the live database and hands you the up/down SQL, and `migrate.WritePair` drops that straight into the runner's on-disk format. See [migrations](migrations.md) for both. When both run at startup, run `AutoMigrate` again after the runner applied something: [using hand-written migrations with AutoMigrate](migrations.md#using-hand-written-migrations-with-automigrate).

Instances of a rolling deployment may all call `AutoMigrate` as they start: its changes are made [under a lock](migrations.md#starting-several-instances-at-once), once.

## Online vs offline changes

The question that decides how you sequence a migration: can it run while the old code is still serving traffic? An *online* change is backward-compatible — the running application keeps working across it. An *offline* change is not, and needs the app stopped, or a multi-step expand/contract dance, to avoid errors during the window when schema and code disagree.

| Change | Online? | Note |
| --- | --- | --- |
| add a nullable column | yes | old code ignores it; with a `default:` SQL Server writes it into every row and locks the table meanwhile |
| add a table or index | yes (usually) | index builds can lock — check your backend |
| add a `NOT NULL` column with a default | usually | fine if the backend backfills; else two steps |
| drop a column | no | old code may still `SELECT` it |
| rename a column | no | nothing sees both names at once |
| retype / narrow a column | no | can fail on existing rows; on Postgres a running program [goes on writing the old type](postgres.md#after-a-change-to-a-table) |

The safe pattern for an offline change is *expand then contract*, spread across deploys: first add the new shape and make the app write to both old and new (an online change), deploy that, backfill, then in a later migration remove the old shape once no running code depends on it. Each individual migration stays online even though the net change is not. `GenerateMigration` leans the same way on purpose: it emits additive parts live and comments out the destructive `DROP` / `ALTER ... TYPE`, so you opt into the dangerous step deliberately, on its own schedule, after the expand phase has shipped.

## Ordering migrations with app deploys

Schema and code are deployed by different mechanisms, so their order matters. The rule follows directly from the online/offline split:

- **Additive, online change:** migrate *before* the code that uses it deploys. The new column exists and sits unused until the new binary rolls out — harmless.
- **Destructive, offline change:** deploy the code that stops using the old shape *first*, let it fully roll out, then migrate to remove it. Migrating first would break the still-running old code.

So an additive change migrates ahead of the deploy; a destructive change migrates behind it. Fold the runner into your deploy pipeline accordingly — a pre-deploy step for the additive case, a post-deploy step (after the rollout is confirmed) for the contract half of an expand/contract. The runner is safe to invoke every deploy: `Up` skips already-applied versions and only runs what's pending, so a no-op deploy costs one ledger read. An older program on a database that a newer one has migrated is an error, unless you [allow it for rolling updates](#rolling-updates-old-and-new-program-on-one-database).

```go
m := migrate.New(sess) // ledger table: schema_migrations
n, err := m.Up(ctx, migs) // apply all pending in version order; n = how many ran
if err != nil {
	return err
}
log.Printf("applied %d migration(s)", n)
```

`UpTo(ctx, migs, version)` pins a deploy to a specific version when you want to advance in controlled increments rather than to head.

`Up` runs only the migrations numbered above the applied version: the ledger records one version, not each step that ran. A migration merged with a number below what production already applied is never run, and `Status` reports it as reached. When branches add migrations in parallel, give each a version that sorts after everything deployed (a timestamp version does this), and renumber a merged migration that falls behind before it ships; see [versions below the ledger](migrations.md#versions-below-the-ledger).

### Several instances booting at once

An application that migrates at startup often has several replicas starting together. On SQLite, Postgres and SQL Server that is safe: each step's transaction serializes the runners, so every version is applied exactly once. On MySQL, and for no-transaction steps, one instance runs the step and the others get an error meanwhile: run migrations from a single deploy step there. See [transactional steps](migrations.md#transactional-steps) for the locking and retry rules. [Migrations in Go](migrations.md#several-instances-of-the-app) take turns on every backend.

### Rolling updates: old and new program on one database

During a rolling update the new version of the app migrates the database while instances of the old version still run, and any of those may restart: a crash, a node that moves, a scale-up. The old program then finds a database at a version that none of its migrations has. By default its `Up` returns an error that matches `migrate.ErrDatabaseAhead` and names both versions, and runs nothing:

```
migrate: the ledger in table "schema_migrations" is at version 7, but the list of migrations ends at 5; add the newer migrations to the list, or allow this with WithNewerVersionAllowed
```

That is the safe answer when nobody planned for it, since the runner can't know whether the old program works with the new schema: an old build started by mistake, or a migration file that was left out of the build. If your migrations are ones the running version can work with (see [online vs offline changes](#online-vs-offline-changes)), allow it:

```go
m := migrate.New(db, migrate.WithNewerVersionAllowed())
n, err := m.Up(ctx, migs) // 0, nil on a database that is ahead of migs
```

A program that wants to start on such a database only in some cases, or to say something of its own, leaves the option out and tests for the error:

```go
if _, err := m.Up(ctx, migs); errors.Is(err, migrate.ErrDatabaseAhead) {
	log.Printf("a newer version has migrated the database: %v", err)
} else if err != nil {
	return err
}
```

The option has to be in the version that is running *before* the update, because it is the old program that needs it. So set it in the app from the start, or ship it one release ahead of the first migration that relies on it. The same goes for a deploy you take back: the previous version starts on the migrated database only with the option, or after you ran `DownTo` with the new version's migrations. `Rollback` and `DownTo` of the old program return an error on such a database whatever the option says, since it doesn't have the `Down` scripts.

One rolling update then goes like this: the new version adds a column (version 6) and starts, instance by instance. The first of them applies 6, the others find it applied, and an old instance that restarts finds 6 above its 5 and goes on, without using the column. Once no old instance is left, the next release may drop what only the old version used.

Old and new instances may start at the same moment wherever [several instances may](#several-instances-booting-at-once). The option doesn't cover a dirty ledger: while a step runs outside a transaction (every step on MySQL and MariaDB), the ledger is marked dirty, and an instance that starts just then gets a `*migrate.DirtyError`. Run the migrations from the deploy step there and leave them out of the app's start, or let the instance start again.

[Migrations in Go](migrations.md#status) have the same check by name, and `migrate.WithUnknownNamesAllowed()` allows it.

### Applying a run atomically

To apply a run together with other work, or all-or-nothing across several steps, build the `Migrator` on your own transaction (a run with a no-transaction step is refused); see [running inside your own transaction](migrations.md#running-inside-your-own-transaction).

## Failed steps, the dirty flag, and recovery

On SQLite, Postgres and SQL Server a failing step rolls back whole, so the next deploy simply retries it once the migration is fixed; nothing needs recovering by hand. Statements that can't run in a transaction, such as Postgres `CREATE INDEX CONCURRENTLY` (the usual way to build an index online on a large table), go in a step marked `-- liteorm:no-transaction`; see [steps that can't run in a transaction](migrations.md#steps-that-cant-run-in-a-transaction). Such a step, and every step on MySQL, leaves the ledger **dirty** if it fails part-way, and the runner then refuses to go on until you inspect the database and declare its true version with `Force`; see [the dirty flag and recovery](migrations.md#the-dirty-flag-and-recovery). Getting that right is why destructive steps belong in reviewed migrations you understand, not implicit sync.

## Rollback safety

`Rollback` rolls back the most recent step (or `DownTo(ctx, migs, target)` unwinds down to a version), running the migration's `Down` SQL. A rollback is only as safe as that `Down` script — and some forward changes have no honest inverse. A migration whose `Down` has no statements (empty, or only comments, as `WritePair` writes for an empty down) is irreversible: `Rollback` and `DownTo` refuse it with an error and leave the ledger at that step, so an irreversible step can't be rolled back by accident.

After an error, don't just call `Rollback` again. When the connection breaks or the context ends at the moment a step is completed, the step can be done although the call returned an error, and a second `Rollback` would undo the one before it. Look at `m.Version(ctx)` first, or use `DownTo`, which names the version to end at and can be repeated.

Two cautions worth internalizing: a `Down` that drops a column added by its `Up` will discard any data written to that column since — reversibility of *schema* is not reversibility of *data*. And in production, rolling forward to a fix is usually safer than rolling back, because `Down` runs against data the old schema may not have anticipated. Treat `Down` as a development and staging convenience and a genuine-emergency escape hatch, and prefer a new forward migration for routine corrections. Where a `Down` genuinely can't restore prior state, leave it empty on purpose — an explicit irreversible step is more honest than a lossy one that looks reversible.

## See also

- [Migrations](migrations.md) — `AutoMigrate`, `GenerateMigration`, `Diff`, and the runner API in full.
- [Errors](errors.md) — normalized constraint errors you'll hit while migrating.
- [Backends reference](../reference/backends.md) — how to open each backend for the runner's session.
- Full API: [`liteorm.org/migrate`](https://pkg.go.dev/liteorm.org/migrate) and [`liteorm.org/orm`](https://pkg.go.dev/liteorm.org/orm).
