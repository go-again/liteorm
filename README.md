<div align="center">

<img src="https://liteorm.com/logo.png" alt="LiteORM" width="128" />

# LiteORM

[**Docs**](docs/index.md) &nbsp;·&nbsp; [**Get started**](docs/getting-started.md) &nbsp;·&nbsp; [**API reference**](https://pkg.go.dev/liteorm.org) &nbsp;·&nbsp; [**Agent skills**](skills/)

[![Go Reference](https://pkg.go.dev/badge/liteorm.org.svg)](https://pkg.go.dev/liteorm.org)

</div>

**Lite by design, not by omission.** LiteORM is *lite* because it's **modern**, not minimal — built on a current Go baseline (generics, `iter.Seq2`, `log/slog`, CGo-free pure-Go SQLite) with a small, driver-free core. Being lean is what lets it ship *more*, not less.

One library, **two front-ends over one core**: an explicit, generics-first **`query`** builder *and* a declarative, convention-driven **`orm`** — same backends, same transaction, same normalized errors. Use `orm` for CRUD and drop to `query` for a hot path on the *same* connection. SQLite is CGo-free (via [gosqlite.org](https://pkg.go.dev/gosqlite.org)) — in-process, or a remote server over the network via [quicSQL](https://quicsql.net); Postgres, MySQL, and SQL Server are first-class too. And it's **built for AI-assisted development**: it ships an embedded [database studio](https://github.com/liteorm/studio) with **AI built in**, plus [**Agent Skills**](skills/) so your AI assistant writes correct LiteORM on the first try.

```go
import (
	"context"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type Product struct {
	ID       int64
	Name     string
	Category string
	Price    float64
}

ctx := context.Background()
db, _ := sqlite.Open(ctx, "app.db")
defer db.Close()

_ = orm.AutoMigrate[Product](ctx, db) // create the table (or bring your own schema)

books, _ := query.Select[Product](db).
	Filter(query.And(
		query.Col[string]("category").Eq("books"),
		query.Col[float64]("price").Lt(40),
	)).
	OrderBy(query.Asc(query.Col[float64]("price"))).All(ctx)
```

<div align="center">

<a href="https://github.com/liteorm/studio"><img src="https://liteorm.com/liteorm-studio-1-dark.png" alt="LiteORM Studio — the embedded database admin GUI" width="900" /></a>

</div>

## Why LiteORM

LiteORM keeps its core small: generic, typed APIs, reflection done once per type and cached, no mandatory CGo, and no database driver in the core module. That small core is what frees it to do more:

- **🧩 Two paradigms, one core — no library lock-in.** The `query` builder (typed, low-magic) and the `orm` (declarative, tag-driven) share one `Session`, one dialect, one scanner, and one set of normalized errors. A row fetched via `orm` feeds `query` on the *same* transaction. Each part of your app picks the right tool.

- **⚡ Modern baseline, lean core.** Generics-first: typed result rows and typed `Col[V]` predicates. Rows scan through a plan built by reflection once per type and cached, so a query doesn't re-inspect the struct. The core module pulls in **no** database drivers — each backend (`dialect/sqlite`, `dialect/postgres`, `dialect/mysql`, `dialect/mssql`) is its own module, so your build only carries the driver you use. SQLite is pure Go: cross-compile with plain `go build`, ship static distroless/alpine binaries, no C toolchain — and open it **[encrypted at rest](docs/guides/encryption.md)** with a key, transparent page-level encryption (Adiantum) without a CGo sqlcipher build. `iter.Seq2` streaming, `log/slog` logging, and `gopls modernize` enforced in CI keep it from drifting backward.

- **🤖 Built for agents — AI-native two ways.** The embedded [**studio**](https://github.com/liteorm/studio) turns plain English into SQL through one server-side `WithAI` hook to any model, so your API key never reaches the browser. *Separately*, the repo ships [**Agent Skills**](skills/) and an [`AGENTS.md`](AGENTS.md) so an AI coding assistant writes correct LiteORM without guessing. AI for the people *using* your database and the people *building* against it.

- **🎯 Safe by default.** No implicit lazy loading — eager `Load` is N+1-safe by construction. Soft delete is an explicit tri-state scope, not a magic global filter. Constraint and not-found errors normalize to the *same* sentinels on every backend, so you write the check once.

- **⚙️ Codegen on-ramps when you want them.** Generate compile-time-safe typed columns, models from a live database, or typed Go functions from annotated SQL — and there's a [sqlc plugin](docs/guides/codegen.md) and a [gorm-tag porter](docs/guides/codegen.md). Opt in per need; the runtime path never requires codegen.

## Documentation

- **[docs/](docs/index.md)** — guides and reference. Start at [Getting started](docs/getting-started.md).
- **[pkg.go.dev/liteorm.org](https://pkg.go.dev/liteorm.org)** — the Go API reference.
- **[`skills/`](skills/)** — task recipes for AI agents *using* LiteORM; **[`AGENTS.md`](AGENTS.md)** for agents *developing* it.

## What you get

- **[Query builder](docs/guides/query.md)** — `query.Select[T]` with typed `Col[V]` predicates (`And`/`Or`/`Not`, `In`/`Like`/`IsNull`), typed `OrderBy` (`Asc`/`Desc`) and `GroupBy`, typed aggregates (`Sum`/`Avg`/`Min`/`Max` and grouped `Into`), join helpers, set operations (`Union`/`Intersect`/`Except`), CTEs (`WithCTE`/`WithRecursiveCTE`) and subquery `From`/`JoinSubquery`, row locking (`ForUpdate`/`ForShare`/`SkipLocked`), `DistinctOn`, `IN`-subqueries and `EXISTS`, `Having`, `iter.Seq2` streaming, a CRUD `Repo` with `Upsert` and bulk insert, multi-row `Update`/`Delete` builders with `RETURNING` and correlated `UPDATE … FROM`, window functions (`RowNumber`/`Rank`/`Lag`/…) and scalar subqueries in the SELECT list, and a `Raw[T]` escape hatch.
- **[ORM](docs/guides/orm.md)** — declarative models from `orm:""` (or `gorm:""`) tags, additive `AutoMigrate`, a CRUD Repo, [associations](docs/guides/associations.md) (has-many / has-one / belongs-to / many-to-many) with **N+1-safe eager loading**, typed [hooks](docs/guides/hooks.md) (write, save, and the `AfterFind` read hook), and [soft delete](docs/guides/soft-delete.md) with a unique-index fix.
- **[Field codecs](docs/guides/field-codecs.md)** — transform a field on read/write — a JSON or gob column, an encrypted or compressed `[]byte` — without changing its Go type. Built-in `json`/`text`/`gob`/`unixtime`, a type-safe `codec.Func` for your own (no codegen), and applied in the shared scan layer so it works the **same on both front-ends**.
- **[Transactions](docs/guides/transactions.md)** — `liteorm.Transaction(ctx, db, fn)` for closure-style commit/rollback, and `liteorm.TransactionRetry` that retries the whole unit of work on a normalized serialization/deadlock failure — across every backend.
- **[Observability](docs/guides/observability.md)** — one `Observer` seam around every statement (SQL, args, timing, rows, error) and every begin, commit and rollback, for OpenTelemetry tracing, metrics, or audit, on a connection or a transaction; the built-in `slog` statement logging rides the same event.
- **[Studio + AI](https://github.com/liteorm/studio)** — an **embedded database studio**: a browser admin GUI (browse, filter, edit, follow foreign keys, run SQL, import/export CSV·JSON·SQL) as a stdlib `http.Handler` you mount behind your own auth. **AI is built in** — natural-language → SQL, English filters, and automatic result charts via one server-side `WithAI` hook to any model. It reads your schema through LiteORM, so it knows your relations and types, and its web UI is embedded in the Go module.
- **[Migrations](docs/guides/migrations.md)** — additive `AutoMigrate` plus a two-track model: destructive changes become a *reviewable* migration you apply through a thin runner that reads golang-migrate / goose / plain SQL files.
- **[Normalized errors](docs/guides/errors.md)** — `ErrUnique`, `ErrForeignKey`, `ErrNotNull`, `ErrCheck`, `ErrNoRows`, `ErrDeadlock`, `ErrSerialization`, `ErrLockTimeout`, `ErrReadOnly`, `ErrPermission`, `ErrAuthentication` — the same on SQLite, Postgres, MySQL, and SQL Server, with `ErrExclusion` for the exclusion constraints of Postgres and [the name of the constraint](docs/guides/errors.md#finding-out-which-constraint) a write broke; plus `ErrInvalidArgument` for a value the databases disagree on (NaN, a `uint64` above `math.MaxInt64`) and `ErrUnsupported` for an operation a backend can't carry out, both refused before any SQL runs.
- **[Code generation](docs/guides/codegen.md)** — a typed `<Model>Columns` variable of `query.Column[V]` fields for compile-time column safety, models from a live DB, SQL→typed-Go from annotated queries, a sqlc process plugin, and a gorm→LiteORM tag porter.
- **[SQLite vector / full-text / hybrid search](docs/guides/sqlite-search.md)** — typed vector (sqlite-vec) and FTS5 search, plus reciprocal-rank-fusion **hybrid** search, keyed by your model's primary key.
- **[At-rest encryption](docs/guides/encryption.md)** — open an encrypted SQLite database with a 32-byte key: transparent, page-level encryption (Adiantum), **pure Go — no CGo sqlcipher**. The on-disk file is ciphertext; the `query` builder, `orm`, and migrations all work unchanged above it.
- **[Large objects](docs/guides/large-objects.md)** — a model field that streams content in and out of SQLite (`io.WriterAt`/`io.ReaderAt`) instead of loading a `[]byte` whole; the row holds an id and the bytes live in a sidecar `AutoMigrate` provisions.
- **[Vault](docs/guides/vault.md)** — a SQLite database in a single compressed and/or encrypted container file, queried live in place with per-transaction durability, behind the same `*liteorm.DB`.
- **[Remote SQLite](docs/guides/quicsql.md)** — point `sqlite.Open` at a [quicSQL](https://quicsql.net) server and the same models, `query` and `orm` code and normalized errors run over the network (the guide lists the few features that stay local).
- **[SQLite changesets](docs/guides/sqlite-changeset.md)** — capture, apply, invert, and concat changesets for audit logs, one-way replication, and undo.
- **[Postgres extras](docs/guides/postgres.md)** — LISTEN/NOTIFY and typed JSONB (`->`, `->>`, `@>`) and array (`@>`, `&&`, `= ANY`) operators.

## Design choices

LiteORM is runtime-first: typed predicates and clauses cover the everyday SQL surface, with `Project` and `Raw[T]` as the escape hatch for the rest. Compile-time *column* safety is opt-in through the [codegen](docs/guides/codegen.md) on-ramp rather than mandatory. Eager loading is explicit (`Load`), never lazy, and the soft-delete filter is a scope you can name and change per call.

## Quick start

```go
import (
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

db, _ := sqlite.Open(ctx, "app.db")
defer db.Close()

// Declarative: tag a model, migrate, CRUD.
type Author struct {
	ID    int64
	Name  string
	Email string `orm:"email,unique"`
}
func (Author) TableName() string { return "authors" }

_ = orm.AutoMigrate[Author](ctx, db)
authors := orm.NewRepo[Author](db)
ada := Author{Name: "Ada", Email: "ada@example.com"}
_ = authors.Create(ctx, &ada)

// Explicit: typed predicates on the same DB.
hits, _ := query.Select[Author](db).
	Filter(query.Col[string]("email").Like("%@example.com")).
	OrderBy(query.Asc(query.Col[string]("name"))).All(ctx)
```

Full walkthrough in **[Getting started](docs/getting-started.md)**.

## Packages

| Import path | What it gives you |
|---|---|
| `liteorm.org` | core: `DB` / `Session` / `Tx`, transactions, observers, query plans, normalized error sentinels, capability interfaces (driver-free) |
| `liteorm.org/query` | the explicit builder: `Select[T]`, typed predicates, `Repo[T]`, `Raw[T]` |
| `liteorm.org/orm` | the declarative ORM: models, `AutoMigrate`, `Repo[T]`, associations, hooks, soft delete |
| `liteorm.org/migrate` | the migration runner (`Load`, `Up`/`Rollback`, `WritePair`) |
| `liteorm.org/codec` | field codecs: built-in `json`/`text`/`gob`/`unixtime` and `codec.Func` for your own |
| `liteorm.org/log` | a colored, human-readable `slog` handler for statement logging |
| `liteorm.org/dialect` | the dialect contract, feature flags and capability interfaces, for backend authors |
| `liteorm.org/gen` | codegen: typed columns, models, SQL→Go, the gorm porter |
| `liteorm.org/dialect/sqlite` | CGo-free SQLite backend, local or remote ([quicSQL](https://quicsql.net)) |
| `liteorm.org/dialect/sqlite/search` · `/lob` · `/changeset` | SQLite vector, full-text and hybrid search · streamed large objects · changesets |
| `liteorm.org/dialect/sqlite/vault` | SQLite in a compressed and/or encrypted container file (its own module) |
| `liteorm.org/dialect/postgres` | native pgx backend (+ LISTEN/NOTIFY) |
| `liteorm.org/dialect/mysql` · `liteorm.org/dialect/mssql` | MySQL · SQL Server backends |
| `liteorm.org/cmd/sqlc-gen-liteorm` | a sqlc codegen plugin that emits LiteORM runtime code |

## Migrating

| Coming from | Path |
|---|---|
| **gorm** | `orm` reads your `gorm:"..."` tags as they are; table names and the column names of untagged acronym fields follow the naming strategy, so to open a database gorm created call `orm.UseNamingStrategy(orm.GormNaming)` or give each model a `TableName()` (see [names](docs/guides/from-gorm.md#names-opening-a-gorm-database)). Run [`gen.PortSource`](docs/guides/codegen.md) to rewrite the models to native `orm:"..."` tags and drop the gorm dependency. Differences: eager loading is explicit (`Load`), and soft delete uses tri-state scopes. |
| **sqlc** | keep your annotated `.sql` files — the [`sqlc-gen-liteorm`](docs/guides/codegen.md) plugin emits LiteORM runtime functions from them; or use LiteORM's own annotated-SQL generator. |
| **database/sql** | open a backend, then use `query.Raw[T]` for existing SQL and adopt the builder / ORM incrementally on the same `*sql`-backed connection. |

## Examples

Runnable, smoke-tested programs under [`examples/`](examples/): `blog` (a small end-to-end blog engine — models, associations, nested eager loading, filtered reads, a count, and a transaction), `query` and `orm` feature showcases, `fixtures` (transactional fixture seeding and multi-tenant scoping), `migrate` (the migration runner), `logging` (statement tracing), `search` (vector + full-text + hybrid), `largeobjects` (streamed large objects), `encryption` (at-rest encrypted SQLite), `vault` (a compressed and encrypted database), `queries` (SQL→Go codegen), `gormport` (the gorm porter), `codegen` (typed columns), and `backends` (one program on SQLite, Postgres, MySQL or SQL Server: a field codec, a statement-counting observer, and `TransactionRetry` around a contended read-modify-write) and `withgorm` (LiteORM and GORM in one transaction). The others run on SQLite; [Backends](docs/reference/backends.md) shows how to open Postgres, MySQL or SQL Server instead, with each one's DSN and options. `just example <name>` runs one; `just examples` runs them all.

## Development & contributing

`just` recipes drive everything: `just` (build + test + lint), `just test`, `just test-race`, `just lint`, `just examples`, and `just db-up` / `just test-live` for the live cross-dialect conformance suite (any Docker engine). Architecture, invariants, conventions, and where-to-look live in **[`AGENTS.md`](AGENTS.md)**.

## Supported Go

The two most recent Go releases; the exact pin lives in `go.mod`. See [Supported Go](docs/reference/supported-go.md).

## Sponsors

This project is supported by:

- **[ssh2incus](https://ssh2incus.com)** — an open-source SSH server that connects directly to [Incus](https://linuxcontainers.org/incus/) containers and virtual machines, routing incoming SSH connections to the right instance via the Incus API.
- **[mobydeck](https://github.com/mobydeck)** — a GitHub organization publishing open-source developer tools and infrastructure utilities across Go, C, TypeScript, shell, and Ruby.

If your company benefits from this library and you'd like to be listed here, open an issue.

## License

Apache 2.0. See [LICENSE](LICENSE).
