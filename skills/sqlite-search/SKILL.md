---
name: sqlite-search
description: Use when adding or querying vector (sqlite-vec), full-text (FTS5), hybrid RRF, MATCH-predicate, or spellfix1 fuzzy-correction search on liteorm's SQLite backend, filtering with REGEXP, or selecting the implicit rowid — declaring vec:/fts: indexes, search.For[T], the low-level Vector/FullText handles, sqlite.Regexp, sqlite.RowidCol/Rowid, or dropping to fts/vec SQL with query.Raw.
---

# SQLite search

Import `liteorm.org/dialect/sqlite/search`. These features are SQLite-only and capability-gated: `search.For[T]` takes any SQLite session (the DB, a transaction, a pinned connection, a remote quicSQL handle), the low-level constructors need the DB opened in-process by `liteorm.org/dialect/sqlite`, and both return `sqlite.ErrUnsupportedSession` for any other dialect. Every index is a sidecar table keyed by the model's primary key.

## Declarative (recommended)

Declare the indexes on the model; `orm.AutoMigrate` creates the sidecars and the triggers/hooks that keep them in sync, so plain `Repo.Create`/`Update`/`Delete` need no index calls. Search with the typed helpers, which return models in ranked order.

```go
type Article struct {
	ID        int64
	Title     string
	Body      string
	Embedding []float32 `orm:"-"` // sidecar-only (not a base column)
}

func (Article) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title", "Body"),
		orm.VectorIndex("Embedding", 384).WithMetric(orm.Cosine),
	}
}

orm.AutoMigrate[Article](ctx, db)             // creates articles + articles_fts + articles_vec (+sync)
repo := orm.NewRepo[Article](db)
repo.Create(ctx, &Article{Title: "…", Body: "…", Embedding: vec}) // sidecars sync automatically

s := search.For[Article](db)                                  // typed searcher
near, _  := s.Vector(ctx, queryVec, 5)                        // vector
hits, _  := s.FullText(ctx, search.Term("rocket"), 5)         // full-text
fused, _ := s.Hybrid(ctx, queryVec, search.Term("rocket"), 5) // hybrid (RRF)
for _, h := range near { use(h.Model, h.Score) }
```

- `h.Score`: vector distance for `.Vector` (smaller nearer), BM25 rank for `.FullText` (negative; smaller, so further below zero, is better), RRF score for `.Hybrid` (larger better).
- Soft-deleted rows are excluded automatically (loaded through the orm Repo). An entry whose row is soft-deleted, missing or out of scope is dropped after ranking and the search reads deeper, so it returns up to `k` live rows (a vector index is read at most 4096 entries deep).
- More than one index of a kind → disambiguate with `search.For[Article](db).Field("FieldName")`. With `.Hybrid`, `Field` picks each kind's index covering that field; a kind with no index on it falls back to its only index (several → ambiguity error). No index of the needed kind (on that field) → an error wrapping `search.ErrNoIndex` (also from `Rebuild` on a model with no search index).
- `k` must be positive: every search returns an error for `k <= 0`.

### Declaring: method or tags

- `SearchIndexes() []orm.SearchIndex` — full power: multi-column full-text, `WithWeights`, `WithTokenizer("porter unicode61")`, `WithPrefix(2, 3)` (FTS5 prefix indexes), `WithDetail`.
- Tags for the common case: `vec:"dim=384;metric=cosine"` on the embedding, `fts:"tokenize=porter unicode61"` on a text field (`fts5:` is an alias).
- Tag keys (`;`-separated `key=value`): `vec:` takes `dim` (required), `metric` (`cosine` default, `l2`, `l1`, `hamming`), `encoding` (`float32` default, `int8`, `bit`), `table`, `sync`. `fts:` takes `tokenize` (`+` for a space), `detail` (`full|column|none`), `prefix` (`2,3`), `weights`, `table`, `sync=triggers`, and `external=true` / `contentless=false` (full-text is always external-content). Any other key is a schema error naming the field and key.
- Both declared: a method index replaces a tag index with the same sidecar name. Two method indexes resolving to one name (two `orm.FullTextIndex(...)` both default to `<table>_fts`) are a schema error naming both — give the extra one `.WithName("...")`.

### Sync mode (`.WithSync(...)`)

Tag tokens: `sync=auto` (default) · `sync=triggers` · `sync=hooks` — the `orm.SyncMode` `String()` forms; any other token is a schema error.

- **Triggers** (default for full-text, and for a vector whose embedding is a stored column): SQL triggers keep the sidecar current on *every* write — bulk and raw `query` writes included.
- **Hooks** (default for a sidecar-only `orm:"-"` vector embedding — no column duplication): synced from the orm write path only; writes bypassing the orm are not indexed. On a `*liteorm.DB` the row and its sidecar entry are one transaction (a failed sidecar write or After hook rolls the row back). An upsert indexes under the stored row's key; a row `DoNothing` skips leaves the index alone. With `sync=hooks` on a stored embedding column the entry follows the column (a write without the column leaves it, NULL removes it). Vector only: hook sync on a full-text index (`sync=hooks` or `WithSync(orm.SyncHooks)`) is a schema error.

### Indexing existing rows (`search.Rebuild`)

A sidecar indexes only writes made after `AutoMigrate` provisioned it. After adding an index to a populated table (or adopting a previous table name), call `search.Rebuild[Article](ctx, db)`: FTS5 `'rebuild'` for full-text, and empty-then-copy from the stored embedding column for a trigger-synced vector. A hook-synced vector (`orm:"-"` embedding) has no stored source and is left as is — re-save the rows through the orm (to clear wrong entries first: `orm.DropSearchIndexes[T]`, then `orm.AutoMigrate`). One transaction (joins yours when passed a tx); works on a remote session; `sqlite.ErrUnsupportedSession` on another dialect. Bulk load into a trigger-synced index: `sqlite.DropTriggers(ctx, db, "article_fts_ai", "article_fts_ad", "article_fts_au")` (sidecar name + `_ai`/`_ad`/`_au`; missing names skipped), load, then `orm.AutoMigrate` recreates the triggers and `search.Rebuild` indexes the loaded rows.

## Low-level building blocks

Drive a sidecar by hand when there is no model, or you provision/backfill on your own schedule.

```go
v, _ := search.NewVector(ctx, db, "doc_vecs", 5 /* dim */, search.Cosine) // or OpenVector to attach
_ = v.Add(ctx, id /* int64 */, emb /* []float32 */)        // re-Add replaces
keys, _ := v.Search(ctx, queryEmb, 3)                      // []int64, nearest first
scored, _ := v.SearchScored(ctx, queryEmb, 3)              // []Scored{Key, Score=distance}

f, _ := search.NewFullText(ctx, db, "doc_fts")             // or OpenFullText(name, cols...)
_ = f.Add(ctx, id, title+" "+body)
keys, _ = f.Search(ctx, search.And(search.Term("software"), search.Term("flight")), 5)

fused, _ := search.Hybrid(ctx, v, f, queryEmb, search.Term("software"), 4) // []Scored{Key, Score=RRF}
docs, _ := search.Fetch[Doc](ctx, db, keys)                 // or FetchScored from []Scored; preserves order
```

Query builders (re-exported, no gosqlite import): `Term`, `Phrase`, `Prefix`, `And`, `Or`, `Not`, `Near`, `InColumn`, `RawQuery` (FTS5 syntax passed through). All but `RawQuery` match user text literally (`InColumn`'s column name too; an unknown column is an error); several words in `Prefix` are a phrase whose last word is the prefix. Metrics: `orm.Cosine` (the default via `orm.VectorIndex(...)`), `orm.L2`, `orm.L1`, `orm.Hamming`; `orm.Metric` and `search.Metric` are the same type (`dialect.VectorMetric`). Typed index options: `WithDetail(orm.FTSDetailFull|FTSDetailColumn|FTSDetailNone)`, `WithEncoding(orm.VectorEncodingFloat32|VectorEncodingInt8|VectorEncodingBit)`, `Content` = `orm.FTSContentExternal` (the only supported mode). RRF tuning (`search.FusionOption`): `search.WithFusionK(60)`, `search.WithFusionWeights(wVec, wText)`.

### Custom projection: `*SQL` + `query.Raw[T]`

When your row shape diverges from the model — extra computed columns, a JOIN, a non-ranking filter, a `Score`/`Distance` projection — drop below `search.For[T]` and compose the SQL through gosqlite's typed `fts.SearchSQL` / `vec.KNNSQL` (with their `WithSelect` / `WithJoin` / `WithFilter` options), then execute it with `query.Raw[T](ctx, sess, sql, args...)`. That is the **canonical, intended executor for `*SQL`-returning APIs — the typed pipeline's final step, not a raw-SQL escape hatch.** Reach for `search.For[T]` when you want model-shaped ranked results; drop one level down when the shape diverges.

```go
g, _ := sqlite.Native(db)                                       // the in-process *gosqlite.DB
vecTbl, _ := vec.Open(g.DB, "docs_vec", 384, vec.Options{Metric: vec.Cosine}) // match the declared index
q, args, _ := vecTbl.KNNSQL(queryEmb, 10,                      // selects rowid (= the PK) and distance
    vec.WithSelect("docs.title"),
    vec.WithJoin("JOIN docs ON docs.id = docs_vec.rowid"),
    vec.WithFilter("docs.source = ?", src))
hits, _ := query.Raw[searchHit](ctx, db, q, args...)          // searchHit: ID `db:"rowid"`, Distance `db:"distance"`, Title `db:"title"`
```

## MATCH in a composed query

`query.Match(query.Col[string]("col"), q)` is the SQLite `MATCH` operator as a composable predicate — for filtering an FTS5 / spellfix1 / sqlite-vec virtual table inside an ordinary `query.Select` or `orm.Repo` chain, alongside `OrderBy`/`Limit`/other `Filter` predicates. It is feature-gated (rejected at build time off SQLite). Narrower than `search.For[T]` (which returns *ranked* models): use `Match` when you want the operator inside your own query, `search.For[T]` when you want ranking.

```go
hit, _ := orm.NewRepo[Vocab](db).
    Filter(query.Match(query.Col[string]("word"), term), query.Col[int]("scope").Unvalidated().Le(2)).
    OrderBy(query.Asc(query.Col[int]("distance"))).
    First(ctx)
```

`scope` is a vtab HIDDEN column (it constrains the search but isn't on the model), so the predicate column is marked `.Unvalidated()` — typed and quoted, but exempt from the model-schema validation that would otherwise reject it. The same applies to FTS5 / sqlite-vec hidden constraint columns.

## Fuzzy correction (spellfix1)

A spellfix1 vocabulary is a *global* virtual table (not a per-model sidecar), so it isn't declared on a model — `search.NewSpellfix` gives a typed handle (create + populate + correct), no raw SQL:

```go
sf, _ := search.NewSpellfix(ctx, db, "vocab")             // create (idempotent)
_ = sf.Add(ctx, "kennedy", "jefferson", "lincoln")        // one tx; dups ignored
hits, _ := sf.Correct(ctx, "kenedy", search.WithCorrectLimit(3)) // []Correction{Word,Distance,…}, nearest first
```

Also `Size`, `Drop`, `OpenSpellfix`, `WithCorrectDistance(n)`. Importing the `search` package registers the module. To fold a vocabulary match into a *larger* query, `query.Match(query.Col[string]("word"), term)` works against the vtab directly (bind a model, `OrderBy(query.Asc(query.Col[int]("distance")))`).

## Custom SQL functions / REGEXP

gosqlite registers scalar functions globally, so they work through liteorm with no glue. For REGEXP, blank-import `gosqlite.org/ext/regexp/auto`, then filter with the typed predicate `sqlite.Regexp(col query.Column[string], pattern)`. It composes with `query.And`/`Or`/`Not`; when the pattern is left-anchored (`^…`) it adds the implied `GLOB` prefix so SQLite can range-scan an index on the column and run the RE2 match only on that range (an unanchored pattern is a plain `REGEXP`). It is gated on `dialect.FeatRegexp`: on another backend the query fails at build time.

```go
docs, err := query.Select[Doc](db).
	Filter(sqlite.Regexp(query.Col[string]("title"), `^Intro to .* with Go$`)).
	All(ctx)
```

## Implicit columns (rowid)

`sqlite.RowidCol()` is the implicit `rowid` as a typed `query.Column[int64]` (an `.Unvalidated()` column), and `sqlite.Rowid()` is the same as a projection `query.Expr` — so a query can filter/order/pluck/project the row key without a raw `query.RawExpr("rowid")`:

```go
rows, _ := query.Into[Item, reindexRow](ctx,
    query.Select[Item](db).OrderBy(query.Asc(sqlite.RowidCol())),
    sqlite.Rowid(), query.Name("title"))           // typed projection, no raw fragment
ids, _ := query.Pluck[Item, int64](ctx, query.Select[Item](db), sqlite.RowidCol())
```

On an INTEGER PRIMARY KEY table `rowid` is an alias of the PK column, so a Rowid projection reports the PK's name; it's most useful on string-keyed models where `rowid` is a distinct implicit column.

## Pitfalls

- Declarative trigger-mode keeps the index current on all writes; **hook-mode** indexes only sync through the orm Repo — a raw `query` insert won't be indexed.
- `Score` is larger-is-better for `.Hybrid` (RRF) but smaller-is-better for `.Vector`/`SearchScored` (distance) and `.FullText` (a negative BM25 rank). Don't compare across them.
- Full-text requires an `int64` primary key (FTS5 is keyed by the integer rowid; a string-PK model errors at migrate). Vector search supports both `int64` and string PKs.
- `search.OpenVector` attaches to `float32` sidecars only; search an `int8`/`bit` index through `search.For[T]`, which uses the declared encoding. Hook sync quantizes a `[]float32` embedding into an `int8`/`bit` sidecar; a trigger copies the base column unchanged, so a trigger-mode `int8`/`bit` index expects that column to hold already-encoded vectors.
- A declared vector index defaults to `orm.Cosine`; the low-level `NewVector`/`OpenVector` take the metric explicitly (zero value `search.L2`).
- A search on a non-SQLite session (Postgres, MySQL, SQL Server) returns `sqlite.ErrUnsupportedSession`; the low-level constructors also return it for a transaction or remote session.
- **Virtual tables don't honor `ON CONFLICT`.** A vtab's `xUpdate` callback sees an INSERT but not the statement's `ON CONFLICT … DO NOTHING` clause (spellfix1, FTS5, sqlite-vec all ignore it), so an `Upsert(..., OnConflict(...).DoNothing())` against a vtab won't dedup. For idempotent inserts use `Create` and swallow the duplicate — `if err := repo.Create(ctx, &v); err != nil && !errors.Is(err, liteorm.ErrUnique) { return err }` — or, for a spellfix1 vocabulary, `search.NewSpellfix(...).Add(ctx, words...)`, whose vocabulary is a set — the spellfix1 virtual table drops duplicate words.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/sqlite/search and https://pkg.go.dev/liteorm.org/dialect/sqlite
