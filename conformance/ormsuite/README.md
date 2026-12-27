# ormsuite

An integration test suite for liteorm's declarative `orm` front-end, organized by topic over one shared set of models. It exercises the **orm surface** the way an application uses it — writes, reads, scopes, associations, eager loading, hooks, transactions — and every topic runs unchanged on SQLite, Postgres, MySQL, and SQL Server.

It complements the scenario-style `conformance` suite next door: that one proves the *core contracts* hold on every backend; this one checks the application-level workflows built on them.

## Coverage by topic

| File | What it covers |
| --- | --- |
| `create_test.go` | `Create`, `CreateInBatches`, `Save` (upsert-by-identity), `FirstOrCreate` |
| `firstorinit_test.go` | `FirstOrInit` — load-or-prepare without persisting |
| `automigrateall_test.go` | `AutoMigrateAll` over several models, re-run as a no-op, pointer models, non-struct rejection |
| `query_test.go` | `First` / `Find` / `Exists`, typed predicates, limit/offset |
| `findinbatches_test.go` | `FindInBatches` keyset batch scan, abort-on-error, single-PK guard |
| `batches_test.go` | `FindInBatches` paging the view once, a re-run `Preloader` dropping removed relations, `CreateInBatches` all or nothing |
| `update_test.go` | `Update` (bumps `autoupdatetime`), `Updates` + `Select`/`Omit`, multi-row update builder |
| `delete_test.go` | `Delete`, `ForceDelete`, multi-row delete builder |
| `scopes_test.go` | reusable `Scope[T]` filters, soft-delete tri-state (with / include / only deleted) |
| `multitenant_test.go` | tenant isolation via an explicit scope and context-stamped writes (no hidden filter) |
| `fixtures_test.go` | declarative, transactional (atomic) graph seeding |
| `count_test.go` | `Count`, grouped count via `Into` |
| `aggregate_test.go` | `Sum`/`Avg`/`Min`/`Max`/`CountCol`, `GROUP BY` + `HAVING`, single-column pluck |
| `predicates_test.go` | `In`/`NotIn`, `Or`/`Not`, `Like`, ranges, `DISTINCT` |
| `zero_raw_sql_test.go` | the typed predicates and fields that replace raw SQL fragments, across dialects |
| `joins_test.go` | inner and left joins across tables with cross-table projection |
| `pagination_test.go` | keyset ("cursor") pagination and classic limit/offset |
| `iterate_test.go` | lazy row streaming via `iter.Seq2` (range-over-func), early break |
| `expressions_test.go` | atomic updates with `Set` and `ToExpr`, `Inc` or `Dec` (increment/decrement, computed bulk update) |
| `customtypes_test.go` | custom scalar types (`driver.Valuer`/`sql.Scanner`): CSV and JSON columns |
| `hooks_test.go` | `Before*`/`After*` lifecycle hooks |
| `transaction_test.go` | commit / rollback, nested savepoints, orm↔query interop on one transaction |
| `txcompose_test.go` | a repository function over `liteorm.Session` composes onto a `*DB` or a transaction |
| `upsert_test.go` | `OnConflict` upsert (query + `orm.Repo.Upsert`) |
| `upsert_getbykeys_restore_test.go` | `orm.Repo.Upsert`, `GetByKeys` (batch by PK), `Restore` (un-soft-delete) |
| `rowsaffected_test.go` | keyed `Update`/`Delete` return `ErrNoRows` on no match |
| `associations_test.go` | belongs-to, has-one, has-many, many-to-many, self-referential writes + the `Assoc` handle |
| `writestate_test.go` | a soft `Delete` leaves the struct holding the stored deletion time; `Append` of a never-created target links nothing |
| `preload_test.go` | N+1-safe eager loading: dotted `LoadPath`, multi-path `Preloader` |
| `filteredload_test.go` | filtered and ordered eager load (`LoadWhere`/`LoadOrderBy`), one query |
| `compositepk_test.go` | composite primary keys (multi-column `Get`/`Update`/`Delete`) |
| `polymorphic_test.go` | polymorphic has-many / has-one (`owner_id` + `owner_type`), cross-owner isolation |

## Shared models and helpers

The suite shares one model set (`User` with `Account`, `Pets`, `Company`, `Manager`, `Team`, `Languages`, `Toys`), a `Config`-driven `GetUser`/`seedUser` builder, `AssertEqual`/`AssertObjEqual`/`CheckUser` helpers, and a `TestMain`-opened `DB`. Every test starts with `useDB(t)`, which empties the shared tables and hands the test its `DB`, so tests pass alone, in any order and repeated (`-count=3 -cpu=1,4`). They share the tables, so they don't run in parallel. The tests follow liteorm's explicit semantics:

- **Writes never cascade a graph.** `seedUser` persists a user's associations explicitly (create the company, then the user, then the account and pets, then attach languages) — there is no implicit save of the whole object tree.
- **No lazy loading.** A relation is materialized only by an explicit `Load`/`Preloader` call; the preload tests assert each level costs exactly one batched query.
- **Reads drop to the query builder for SQL the Repo doesn't model.** Joins, aggregates, `DISTINCT`, pluck, streaming, and cursor pagination use `query.Select[T]` on the same `DB` — proving the two front-ends share one core and one transaction.

## Running

By default the suite runs on **CGo-free SQLite** (a throwaway temp database). The suite lives in the `conformance` module:

```
cd conformance && go test ./ormsuite/
```

To run it against a server database, select the dialect with `LITEORM_DIALECT` (`postgres`, `mysql`, `mariadb` or `mssql`) and provide the matching DSN (`LITEORM_PG_DSN`, `LITEORM_MYSQL_DSN`, `LITEORM_MARIADB_DSN` or `LITEORM_MSSQL_DSN`):

```
cd conformance && LITEORM_DIALECT=postgres LITEORM_PG_DSN=... go test ./ormsuite/
```

`just test-ormsuite` runs it against SQLite and every live server in turn (start them with `just db-up` first).
