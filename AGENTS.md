# AGENTS.md

Onboarding for AI agents and humans **developing** this repository. Read it top-to-bottom to be productive within a few minutes. (Agents *using* liteorm as a dependency want [`skills/`](skills/) instead; end users want [`README.md`](README.md) and [`docs/`](docs/index.md).)

---

## What this is

liteorm is a Go data-access library with **two front-ends over one driver-free core**:

- **`query`** — an explicit, generics-first SQL builder (`Select[T]`, typed `Col[V]` predicates, a CRUD `Repo[T]`, `Raw[T]`).
- **`orm`** — a declarative, tag-driven layer (models, `AutoMigrate`, associations, hooks, soft delete) built on the same core.

Both run against four backends — SQLite (CGo-free, via the sibling `gosqlite.org`), Postgres (native pgx), MySQL, and SQL Server — and surface the same normalized errors.

Supported Go: the **two most recent releases** (the pin lives in `go.mod`; never name versions in prose). Modern idioms — generics, `iter.Seq2`, `log/slog`, `strings.SplitSeq`, `reflect.TypeFor` — are used freely; `just lint` runs the `modernize` analyzers.

## Architecture in one paragraph

The **core module `liteorm.org` carries zero database drivers**. It defines lean contracts (`Querier`, `Rows`, `Result`, `Beginner`, `BackendTx`, `Session` in `querier.go`/`db.go`), demand-driven capability interfaces (`LastInsertIder`, `BulkInserter` with its `RowSource`, `StatsProvider`, `PoolSizer`, `ConnPinner` in `capability.go`; RETURNING/OUTPUT needs no interface, it is gated by the dialect's `Feature` bits), normalized error sentinels (`errors.go`), a `Dialect` contract with a `Feature` bitset (`dialect/`), an internal SQL generator (`internal/sqlgen`), a reflect-cached scanner (`internal/scan`), and the two front-ends (`query/`, `orm/`), plus `migrate/`, `codec/` and `log/`. Codegen (`gen/`) and each **backend are their own modules** (`dialect/sqlite`, `dialect/postgres`, `dialect/mysql`, `dialect/mssql`) that implements the core contracts and is wired in at `Open` time, so the core's dependency graph stays driver-free. A `go.work` ties the modules together for local development.

## Repository layout

**Core module `liteorm.org` (driver-free):**

```
querier.go        Querier / Rows / Result / Beginner / Tx / Session contracts
db.go             *DB and *Tx (both are Session)
row.go            Row and QueryRow
capability.go     LastInsertIder / BulkInserter + RowSource / StatsProvider / PoolSizer / ConnPinner (demand-driven)
errors.go         normalized error sentinels
dialect/          Dialect contract + Feature bitset + SchemaRules + Field + optional capabilities (SchemaRuler, Introspector, IndexDefinitionIntrospector, TableRenamer, TableLocker, DatabaseLocker, SchemaChangeLocker, MigrationLocker, Savepointer, ColumnTypeAlterer, ColumnTypeCanonicalizer, NativeTypeMapper, …)
internal/sqlgen/  the SQL generator: Select/Insert/Update/Delete + 4 dialect renderers
internal/goclass/ Go type name → storage class (bool, narrow/wide int, float, bytes, time, text) for column types and rowid keys
internal/relkey/  which columns join an association, for the schema builder and the gorm porter
internal/scan/    per-model scan-plan cache (All / First / Each / Into) + shared tag resolver
internal/sqladapter/  shared database/sql → core adapter (sqlite/mysql/mssql)
internal/sqlerr/  shared driver-error → sentinel classification (each backend's code table)
internal/invalidarg/  resolves each driver.Valuer once and checks every argument before a statement (ErrInvalidArgument)
internal/savepoint/  which savepoints of a transaction are open; internal/pinned/  what a RunPinned callback has open
query/            Select[T], predicates, subqueries, JSON/array ops, Repo[T], Raw[T]
orm/              schema, indexes, AutoMigrate (incl. table adoption), Repo, relations, Load, hooks, soft delete, introspect
migrate/          the migration runners: SQL files by version (Load, Up/Rollback, WritePair, splitStatements) and Go functions by name (GoMigrator)
codec/            field codecs (json, text, gob, unixtime, Register) applied by the shared scan layer
log/              the slog handler behind liteorm's query logging
```

**Separate modules (own `go.mod` with no `replace` directives; in development `go.work` uses them and replaces each published one, at the required version, with its directory):**

- `gen/` — codegen: typed columns, models, SQL→Go, the gorm porter.
- `dialect/sqlite` — wraps the sibling `gosqlite.org`; `/search` (vector + FTS5 + RRF), `/lob` (chunked large objects) and `/changeset` (SESSION ext) are sub-packages of this module so they add no deps to plain-backend users.
- `dialect/sqlite/vault` — a compressed and/or encrypted single-file container (gosqlite's vault VFS); its own module, nested under `dialect/sqlite`.
- `dialect/postgres` — native pgx; `listen.go` adds LISTEN/NOTIFY.
- `dialect/mysql`, `dialect/mssql` — over `internal/sqladapter`.
- `conformance/` — the cross-dialect test suite (one scenario set, run against every backend; live DBs gated behind `LITEORM_*_DSN`).
- `cmd/sqlc-gen-liteorm/` — a sqlc process plugin; `plugin/codegen.proto` is sqlc's plugin protocol, **vendored** with its MIT notice, and `plugin/codegen.pb.go` is generated from it (`just proto`) — do not hand-edit either.
- The embedded database studio (admin GUI, a stdlib `http.Handler`) is a **separate module and repository**, [`liteorm.org/studio`](https://pkg.go.dev/liteorm.org/studio) — it is not part of this repo. It depends only on the driver-free core (you pass it an opened `*liteorm.DB`).
- `examples/*` — runnable, smoke-tested programs, each its own module.

Dot-prefixed top-level dirs (`.plans/` for planning notes, plus local dependency-source mirrors) are local-only working state, gitignored; no code, build step or shipped doc may depend on them.

## Fragile invariants you must not break

1. **The core stays driver-free.** `liteorm.org` (root) must import no backend and no driver. Backends depend on the core, never the reverse. A feature that needs a driver type lives in that backend's module (and exposes it via a backend accessor like `sqlite.Native`/`sqlite.PinNative` or `postgres.Pool`), never on the core's public surface.
2. **Placeholders are rendered late.** Predicates and builder fragments emit `?` markers; `internal/sqlgen` renumbers every `?` to the dialect's placeholder (`$n` / `?` / `@pN`) in one global pass at `Build` time. Never bake a dialect-specific placeholder into a predicate or a fragment.
3. **Dialect-specific operators are `Feature`-gated.** JSONB/array operators and any non-portable SQL carry a `Predicate.feat` (or check `d.Features()`), enforced in `query.resolved()` *before* rendering, so an unsupported operator fails at build time, not as opaque SQL. Every other dialect difference follows the same rule: never branch on `d.Name()` or compare against a dialect value. A yes/no difference in SQL shape is a `Feature` flag (append to the const block to keep bit positions stable); one that only `orm` and `migrate` need for schema statements is a field of `dialect.SchemaRules`, read with `sqlgen.SchemaRules(d)`; one that produces SQL text or a value is an optional capability interface in `dialect/` that callers type-assert, falling back to the standard form. `dialect/nameguard_test.go` fails on a dialect name or identity branch anywhere in the core module.
4. **Capability interfaces are demand-driven.** A backend implements `LastInsertIder`/`BulkInserter`/`StatsProvider`/`PoolSizer`/`ConnPinner` only when it can; front-ends type-assert and fall back. Don't widen a core interface to add an optional capability.
5. **Soft-delete uniqueness is dialect-aware.** A unique column under soft delete gets a *partial* unique index (SQLite/Postgres/SQL Server) or a *functional* index (MySQL, which lacks partial indexes). Keep both paths.
6. **The sqlc plugin's protobuf is vendored.** `cmd/sqlc-gen-liteorm/plugin/codegen.proto` is sqlc's file and `codegen.pb.go` is generated from it; re-vendor the `.proto` and regenerate with `just proto`, never edit either by hand. `just modernize` skips `.pb.go`/`.gen.go` (like golangci skips generated files).
7. **Example generator helpers are not named `main.go`.** The `examples` recipe runs every `examples/**/main.go`; a codegen helper (e.g. `examples/queries/generate/`) uses `gen.go` so the runner skips it while `go generate` still compiles it.
8. **Generic types are thin.** The compiler makes a copy of every method of a generic type for each type argument, called or not, so what `orm.Repo[T]`, `query.SelectBuilder[T]` or `query.Column[V]` do lives in a type-free core that works on the model's `reflect.Type`, and the generic methods only forward to it. `just generic-size` (part of `just lint`) fails when one more model compiles to more code than its limit, and when a call of reflect's `MethodByName` with a name that isn't a constant makes the linker keep every method of every type.

## Conventions

- **Comments describe the contract for a consumer — never internal provenance.** No references to internal plans, phases, research, or design lineage; no "ported from X" / competitor-framing. A comment says *what the code does and the invariant it holds*. Keep planning context in the gitignored `.plans/` only.
- **Committed tooling is generic.** The `justfile` and any committed script must not assume a personal environment.
- **`interface{}` is `any`.** Always.
- **Error messages start with the creating package's Go name and a colon** (`orm:`, `query:`, `migrate:`, `dialect:`, `sqlite:`, `lob:`, `postgres:` …). The root package and every `internal/` package use `liteorm:`, since users never see internal package names; a `package main` command uses its command name (`sqlc-gen-liteorm:`). The text after the prefix is lower-case, apart from an identifier it names, with no trailing period. A wrapping layer adds its own prefix once and never repeats context the wrapped error already carries; a format that starts with a verb (`"%w: …"`) adds none. A helper whose every caller wraps its error with the prefix and the context may return an unprefixed detail, listed in `wrappedDetails`. `errprefix_test.go` enforces the rule across every workspace module (examples, `conformance/` and tests are exempt).
- **US English, everywhere:** code, comments, identifiers, messages, tests, docs, skills, scripts and file names. `just spell-check` is part of `just lint` and CI. It can't know every word: when it misses one, fix the word and add it to `dev/spell-check.sh`.
- **Markdown:** never hard-wrap prose (one long line per paragraph); no version numbers in prose; no "recent additions" / changelog holding sections — content goes in its feature-section home.
- **errcheck** is excluded for `_test.go` and `examples/`; new library code is fully checked — don't smuggle logic into an excluded path.
- **Git:** never commit or push without explicit per-action authorization; commit messages describe the diff and carry no AI/tool trailers.

## Common tasks

| Task | Command |
|---|---|
| Build / test / lint | `just build` · `just test` · `just lint` |
| One named test | `just test-one TestHybridFusion` |
| Race detector | `just test-race` |
| Format check / apply | `just fmt-check` / `just fmt` |
| Run / smoke-test examples | `just example <name>` / `just examples` |
| Live cross-dialect suite | `just db-up` then `just test-live` (any Docker engine) |
| Full CI locally | `just ci` |
| Check the spelling | `just spell-check` |
| List recipes | `just --list` |

`just` is convenience over vanilla `go test ./...`; the multi-module sweeps iterate `go.work`.

## When asked to add a feature

First: **which layer owns it?**

- **New SQL shape** (a clause, set op, locking) → `internal/sqlgen` (model + render across all four dialects + a `Feature` flag if non-portable), then surface it on the `query` builder.
- **New typed operator / predicate** → `query/predicate.go` (or `query/jsonarray.go` / `query/subquery.go`); gate non-portable ones via `Predicate.feat`.
- **ORM behavior** (a Repo method, association, hook, migration rule) → `orm/`.
- **A backend capability** → that backend's module, exposed via a capability interface + a backend accessor; never leak the driver type into the core.
- **Codegen** → `gen/` (and the sqlc plugin in `cmd/sqlc-gen-liteorm/` if it's a sqlc-side concern).

Always:

1. Add tests next to the code, and a `conformance` scenario if it touches SQL the four backends must agree on — run it live (`just db-up && just test-live`).
2. `just lint` and `just test` green before reporting done.
3. **Update the docs the change touches, in the same change:** the package doc comment and the doc comments (pkg.go.dev), the relevant `docs/guides|reference/*.md`, the matching `skills/<name>/SKILL.md` (skills ship to consumers and go stale silently — treat them as part of the feature), and `README.md` only if the landing surface changes. Don't quote test counts in user-facing docs.

## Where to look for what

| Question | File |
|---|---|
| Core contracts / capabilities (`ConnPinner`, `DB.RunPinned`) | `querier.go`, `capability.go`, `db.go` |
| Error normalization | `errors.go` + each backend's `normalizeError` |
| SQL rendering / placeholder renumbering | `internal/sqlgen/sqlgen.go` (Select) · `mutate.go` (Insert/Update/Delete) · `dialects.go` (4 renderers) |
| Typed predicates / JSON / array / subquery | `query/predicate.go` · `jsonarray.go` · `subquery.go` |
| Row scanning / tag resolution | `internal/scan/scan.go` · `tags.go` |
| ORM schema / tags / relations | `orm/schema.go` · `orm/relations.go` · `internal/relkey/` |
| Eager load (N+1-safe) / m2m attach | `orm/load.go` |
| Hooks | `orm/hooks.go` |
| AutoMigrate / introspection / diff | `orm/migrate.go` · `orm/schemalock.go` (the lock and retry around the changes) · `orm/introspect.go` · `orm/index.go` (index resolution) · `orm/sqlcanon.go` (predicate matching) · `orm/adopt.go` (previous table names) |
| Migration runner / file formats | `migrate/migrate.go` · `migrate/source.go` · `migrate/emit.go` · `migrate/gomigrate.go` (Go functions) |
| Codegen modes | `gen/gen.go` (columns/models) · `gen/queries.go` (SQL→Go) · `gen/gormport.go` (gorm porter) |
| sqlc plugin | `cmd/sqlc-gen-liteorm/{main,generate,types}.go` |
| SQLite vector/FTS/hybrid · large objects · changesets | `dialect/sqlite/search/search.go` · `dialect/sqlite/lob/lob.go` · `dialect/sqlite/changeset/changeset.go` |
| SQLite backend / accessors | `dialect/sqlite/sqlite.go` (`Open`, `OpenEncrypted`, `Native`, `PinNative`) |
| Postgres LISTEN/NOTIFY | `dialect/postgres/listen.go` |

## Things that look broken but aren't

- **Predicates render `?`, not `$1`** — `internal/sqlgen` renumbers them per dialect at the end. By design.
- **`orm.Repo.Find(ctx)` takes no predicates** — orm reads are scope-only; complex filtering drops to `query.Select` on the same Session. Intentional.
- **`sqlgen.Select.Joins` is `[]Expr`, not `[]string`** — so join `ON` clauses can carry bound args.
- **A subquery renders through a `?`-emitting dialect wrapper** (`query/subquery.go`) so the *outer* query renumbers its placeholders. Don't "fix" it to render `$n` directly.
- **`cmd/sqlc-gen-liteorm/plugin/codegen.pb.go` is generated** from the vendored `codegen.proto` — regenerate it with `just proto`; `just modernize` skips it.

## Last words

When in doubt, find the nearest existing parallel — a sibling predicate, a backend adapter, a conformance scenario — and mirror its shape. The four-dialect render tests in `internal/sqlgen` and the cross-backend `conformance` suite are the safety net; keep them green and live.
