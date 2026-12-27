# LiteORM documentation

LiteORM is a Go data-access library with **two front-ends over one CGo-free core**: an explicit, generics-first **`query`** builder and a declarative, convention-driven **`orm`**. Both run against the same backends, the same transaction, and the same normalized errors — so you use `orm` for CRUD and drop to `query` for a hot path on the same connection without changing libraries.

New here? Start with **[Getting started](getting-started.md)**, and if you're unsure which front-end to reach for, read **[Query or ORM?](guides/query-or-orm.md)** — the one decision that shapes everything else. Coming from gorm? Map what you know in **[Coming from gorm](guides/from-gorm.md)**. Coding with an AI assistant? Set it up with **[AI agents & skills](guides/ai-agents.md)** so it writes correct LiteORM from the start.

## Getting started

- [Getting started](getting-started.md) — install, connect, and your first query and model.
- [Connecting to a database](guides/connecting.md) — opening each backend, DSN shapes, `:memory:`, and config.
- [Query or ORM?](guides/query-or-orm.md) — what each front-end is and which to use for which job.
- [Coming from gorm](guides/from-gorm.md) — the verb-for-verb map and what's intentionally different.
- [Recipes](guides/recipes.md) — copy-paste solutions for common tasks; [Cheat sheet](reference/cheatsheet.md) — the whole API on one screen.

## Querying — the `query` builder

- [The query builder](guides/query.md) — the typed, generics-first builder in one page, with links into each task.
- [Reading data](guides/query-reading.md) · [Joins & subqueries](guides/query-joins.md) · [Advanced SQL](guides/query-advanced.md) (CTEs, window functions, set operations, locking) · [Writing data](guides/query-writing.md) · [Streaming & aggregates](guides/query-streaming.md) · [Raw SQL](guides/query-raw.md).

## Modeling — the `orm` front-end

- [The orm front-end](guides/orm.md) — declarative models, migrate, CRUD, and where to go deeper.
- [Declaring models](guides/declaring-models.md) · [CRUD with the Repo](guides/crud.md) · [Associations](guides/associations.md) (N+1-safe eager loading) · [Hooks](guides/hooks.md) · [Scopes](guides/scopes.md) · [Soft delete](guides/soft-delete.md) · [Conventions](guides/conventions.md).

## Working with data

- [Transactions](guides/transactions.md) — closure helpers, retry, savepoints, and `query`↔`orm` interop on one transaction.
- [Errors](guides/errors.md) — normalized sentinels that are the same on every backend.
- [Field codecs](guides/field-codecs.md) — transform a field on read/write without changing its Go type.
- [Context & session](guides/context-session.md) — the `Session` both `*DB` and a transaction satisfy, and context on every call.
- [Statement logging](guides/logging.md) · [Observability](guides/observability.md) — trace, meter, or audit every statement.

## Schema & migrations

- [Migrations](guides/migrations.md) — additive `AutoMigrate`, reviewable diffs, and the runner.
- [Indexes & constraints](guides/indexes-constraints.md) · [Composite keys](guides/composite-keys.md) · [Code generation](guides/codegen.md) (typed columns, models from a live DB, SQL→Go, the sqlc plugin, the gorm porter).

## SQLite superpowers

- [Which SQLite feature?](guides/sqlite-features.md) — a decision map for the pieces below.
- [Search](guides/sqlite-search.md) (vector / FTS5 / hybrid) · [Large objects](guides/large-objects.md) · [At-rest encryption](guides/encryption.md) · [Vault](guides/vault.md) (compressed & encrypted databases) · [Changesets](guides/sqlite-changeset.md) · [Remote SQLite with quicSQL](guides/quicsql.md) (the same API against a SQLite server over the network).

## Backends & dialects

- [Postgres](guides/postgres.md) — LISTEN/NOTIFY and typed JSONB / array operators.
- [Backends](reference/backends.md) — opening each backend and the capability matrix; [Dialects](reference/dialects.md) — placeholders, quoting, feature flags, schema rules, quirks.

## Tooling

- [Studio](guides/studio.md) — the embedded browser admin GUI with built-in AI, mounted as an `http.Handler`.
- [AI agents & skills](guides/ai-agents.md) — set up your assistant with the shipped Agent Skills.

## Going to production

- [Performance](guides/performance.md) · [Security](guides/security.md) · [Testing](guides/testing.md) · [Concurrency & locking](guides/concurrency.md) · [Deploying migrations](guides/deploying-migrations.md).

## Reference

- [Configuration](reference/configuration.md) — the `Open`-time and DB-level options.
- [Supported Go](reference/supported-go.md) · [Changelog](reference/changelog.md) · [Cheat sheet](reference/cheatsheet.md).
- The complete, always-current API is on [pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org) — and per package: [query](https://pkg.go.dev/liteorm.org/query), [orm](https://pkg.go.dev/liteorm.org/orm), [migrate](https://pkg.go.dev/liteorm.org/migrate), [gen](https://pkg.go.dev/liteorm.org/gen), [dialect/sqlite](https://pkg.go.dev/liteorm.org/dialect/sqlite).

## For AI agents

LiteORM ships first-class support for AI coding assistants — see **[AI agents & skills](guides/ai-agents.md)** for the full setup. In short: if you're an assistant building **with** LiteORM, load the task recipes in [`skills/`](../skills/); if you're working **inside** this repository, read [`AGENTS.md`](../AGENTS.md).
