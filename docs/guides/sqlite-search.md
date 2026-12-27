# SQLite search

The `liteorm.org/dialect/sqlite/search` package adds vector nearest-neighbor, full-text, and hybrid search to LiteORM's SQLite backend. These features are SQLite-only and capability-gated. The typed searches (`search.For[T]`) take any SQLite session — the database opened by `liteorm.org/dialect/sqlite`, a transaction or pinned connection on it, or a remote [quicSQL](quicsql.md) handle — and return `sqlite.ErrUnsupportedSession` for a session on any other dialect. The low-level constructors need the database opened in-process by `liteorm.org/dialect/sqlite` and return the same error otherwise.

Every index is a *sidecar*: your table owns the rows, an FTS5 or vec0 table owns the terms or embeddings, and your model's primary key ties them together. A full-text index needs an integer primary key (FTS5 is keyed by the rowid); a vector index also accepts a single-column non-integer key, such as a string. There are two ways to drive that sidecar. The **declarative** layer (recommended) declares the index on the model and lets `AutoMigrate` provision it and keep it in sync; the **low-level** layer drives the sidecar by hand for callers that own its lifecycle.

## Declarative search (recommended)

Declare the indexes on the model and let `orm.AutoMigrate` own the rest: it creates the FTS5/vec0 sidecar tables and the triggers (or ORM hooks) that keep them current, so ordinary `Repo.Create`/`Update`/`Delete` need no index bookkeeping.

```go
type Article struct {
	ID        int64
	Title     string
	Body      string
	Embedding []float32 `orm:"-"` // sidecar-only (not a base-table column)
}

func (Article) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title", "Body"),
		orm.VectorIndex("Embedding", 384).WithMetric(orm.Cosine),
	}
}
```

`AutoMigrate[Article]` then provisions `articles`, `articles_fts`, and `articles_vec`; from there a plain write keeps every index current:

```go
orm.AutoMigrate[Article](ctx, db)
repo := orm.NewRepo[Article](db)
repo.Create(ctx, &Article{Title: "…", Body: "…", Embedding: vec}) // both sidecars sync automatically
```

Search with the typed searcher `search.For[T](db)`, whose `.Vector` / `.FullText` / `.Hybrid` methods return your models in ranked order:

```go
near, _  := search.For[Article](db).Vector(ctx, queryVec, 5)
hits, _  := search.For[Article](db).FullText(ctx, search.Term("rocket"), 5)
fused, _ := search.For[Article](db).Hybrid(ctx, queryVec, search.Term("rocket"), 5)

for _, h := range near {
	// h.Score is the vector distance for .Vector, the BM25 rank for .FullText, and
	// the reciprocal-rank-fusion score for .Hybrid.
	fmt.Println(h.Model.Title, h.Score)
}
```

Soft-deleted rows drop out of results automatically — the searcher loads through the ORM, which honors the soft-delete scope. A trigger-synced sidecar still holds a soft-deleted row's entry, so when a ranked entry's row is soft-deleted, missing or out of scope, the searcher reads further down the index and returns up to `k` live rows: fewer only when the index ranks fewer than `k` live rows (for a vector index, within its first 4096 entries, the deepest a vec0 query reads). When a model declares more than one index of the same kind, pick one with `search.For[Article](db).Field("FieldName")`. For `Hybrid`, `Field` picks the index of each kind that covers that field; if only one kind covers it, the other kind uses its index when the model declares exactly one of that kind (several are ambiguous and an error). A search on a model that declares no index of the kind it needs (none covering the field `Field` names, when it names one), and a `Rebuild` of a model with no search index, return an error wrapping `search.ErrNoIndex`. The `k` argument is the number of results and must be positive: every search, typed or low-level, returns an error for `k <= 0` before running anything.

### Declaring indexes: method or tags

Both front-ends lower to the same `orm.SearchIndex`:

- A `SearchIndexes() []orm.SearchIndex` method is the typed, full-power form — multi-column full-text, per-column BM25 weights (`WithWeights`), the tokenizer (`WithTokenizer("porter unicode61")`), prefix indexes for fast prefix queries (`WithPrefix(2, 3)`, one FTS5 prefix index per length) and the detail level (`WithDetail`).
- Struct tags cover the common single-field case: `vec:"dim=384;metric=cosine"` on the embedding field, or `fts:"tokenize=porter unicode61"` on a text field. (`fts5:` is accepted as an alias.)

A tag is a `;`-separated list of `key=value` options. The keys are:

- `vec:` — `dim` (required, positive), `metric` (`cosine`, the default, `l2`, `l1` or `hamming`), `encoding` (`float32`, the default, `int8` or `bit`), `table` (the sidecar name) and `sync` (`triggers` or `hooks`).
- `fts:` — `tokenize` (a `+` stands for a space: `porter+unicode61`), `detail` (`full`, `column` or `none`), `prefix` (lengths separated by commas or spaces), `weights` (BM25 weights), `table` (the sidecar name), `sync` (`triggers` only, see below), and `external` / `contentless`, which accept only `external=true` and `contentless=false`: a full-text index always uses external content, the text living on the base table.

Any other key is an error naming the field and the key, so a misspelled option fails schema resolution instead of being ignored.

The `encoding` decides how the sidecar stores each vector. With hook sync, the ORM write path quantizes the model's `[]float32` into an `int8` or `bit` sidecar itself. A trigger copies the base-table column into the sidecar unchanged, so an `int8` or `bit` index in trigger mode expects that column to hold vectors already encoded in the sidecar's format.

When both are present, a method index replaces a tag index with the same sidecar name. Within the method, sidecar names must be unique: two indexes resolving to one name — two `orm.FullTextIndex(...)` without `.WithName(...)`, which both default to `<table>_fts` — are an error naming both. Give each extra index its own name with `.WithName(...)`.

### How writes stay in sync

Each index syncs one of two ways, set with `.WithSync(...)` or a tag's `sync` key, or left to the default. The tag tokens are the `SyncMode` names: `sync=triggers` (`orm.SyncTriggers`), `sync=hooks` (`orm.SyncHooks`) and `sync=auto` (`orm.SyncAuto`, the default); any other token is a schema error.

- **Triggers** — SQL `AFTER INSERT/UPDATE/DELETE` triggers maintain the sidecar, so *every* write stays indexed: bulk inserts and raw `query` writes that never touch the ORM included. This is the default for full-text (the indexed text already lives on the base table, so it costs nothing) and for a vector whose embedding is a stored column.
- **Hooks** — the ORM write path maintains the sidecar. This is the default for a vector whose embedding is sidecar-only (`orm:"-"`, so the vector is not duplicated on the base table); writes that bypass the ORM are not indexed. The row and its sidecar entry are written together: on a `*liteorm.DB` each single-row write of such a model runs in its own transaction, hooks included, so when the sidecar write (or an `After*` hook) fails, the row's write is rolled back too, and with [`CreateWithRelations`](associations.md#creating-a-row-with-its-related-rows) the owner's and every related row's; inside your own transaction, your commit or rollback decides. An [upsert](crud.md#save-upsert-and-find-or-create) indexes the embedding under the key of the row it stored or updated, whatever key the struct holds, and one with `.DoNothing()` leaves the sidecar alone for a row it skips. A sidecar-only embedding is indexed by every create and update of a struct that holds one, and a struct without it leaves the entry as it is. The entry is written before the `After*` hooks run, so such a hook may drop the embedding from the struct to free its memory; a sidecar-only embedding that it sets instead is indexed after it. With `sync=hooks` on an embedding that is a stored column, the entry follows the column: `UpdateOnly(ctx, &a, "title")` changes neither, and storing `NULL` removes the entry. `DeleteMatching` keeps the sidecar current too, with one statement for each row it removes, while `query.Delete` bypasses it and leaves the entries behind. Hooks apply to vector indexes only: a full-text index is always kept in sync by triggers, and declaring hook sync on one, by `sync=hooks` or `WithSync(orm.SyncHooks)`, is a schema error naming the field.

Sidecars are bound to the base table's name, so when `AutoMigrate` adopts a previous table name (`PreviousTableNames` / `WithPreviousTableNames`) it refuses if sidecar tables already exist under the previous or the current name. Drop them with `orm.DropSearchIndexes`, called with the model as declared under the table name they belong to (for the previous table's sidecars, a copy of the model with the previous `TableName()`), adopt, and let `AutoMigrate` provision them again; a newly provisioned sidecar indexes rows written from then on, so fill it from the existing rows with `search.Rebuild` (below). See [Renaming a model's table](migrations.md#renaming-a-models-table).

### Indexing existing rows

A sidecar indexes the writes made after `AutoMigrate` provisioned it, so an index added to a table that already has rows starts empty. `search.Rebuild[T]` fills every index the model declares from its base table, in one transaction:

```go
if err := orm.AutoMigrate[Article](ctx, db); err != nil { // provisions the new index, empty
	return err
}
if err := search.Rebuild[Article](ctx, db); err != nil { // indexes the rows already in articles
	return err
}
```

A full-text index is rebuilt by FTS5 from the base table's text columns. A trigger-synced vector index is emptied and refilled from its stored embedding column (a row whose embedding is NULL gets no entry, and an entry whose row is gone is dropped). A hook-synced vector index has no stored embedding to rebuild from and is left as it is: save the rows with their embeddings through the ORM to index them. Saving a row replaces its entry but removes no other, so when such an index holds wrong entries, empty it first: `orm.DropSearchIndexes[Article](ctx, db)` drops the sidecars of the model, `orm.AutoMigrate` creates them again, and then `search.Rebuild` fills the other indexes and an `Update` of each row, with its embedding set, fills this one. `Rebuild` joins the transaction when you pass one, and works on a remote session too. Run it again after rows were written with the sync triggers dropped. That is the fast path for a bulk load into a trigger-synced index: a sidecar's triggers are named after it with `_ai`, `_ad` and `_au` (`article_fts_ai` …), `sqlite.DropTriggers(ctx, db, names...)` drops them by name (a name that doesn't exist is skipped), and after the load `orm.AutoMigrate` creates them again and `search.Rebuild` indexes the loaded rows.

## Query builders

Full-text queries are built compositionally — there is no raw match-string parsing to get wrong. The same builders feed both the searcher's `.FullText` and the low-level `FullText.Search`:

```go
search.Term("rocket")                                   // a single term
search.Phrase("orbital", "mechanics")                   // an exact phrase
search.Prefix("rock")                                   // words starting with "rock"
search.And(search.Term("software"), search.Term("flight"))
search.Or(search.Term("jazz"), search.Term("blues"))
search.Not(search.Term("space"), search.Term("opera"))  // "space" but not "opera"
search.Near(3, "rocket", "engine")                      // terms within 3 of each other
search.InColumn("title", search.Term("rocket"))         // restrict to one indexed column
search.RawQuery(`title:rocket NOT opera`)               // FTS5 query syntax, passed through
```

Every builder but `RawQuery` matches its input literally, so text from a user is safe to pass: FTS5 syntax in it (quotes, `*`, `OR`, a `column:` filter) is not interpreted. The column name of `InColumn` is quoted too, and a name the index has no column for is an error from the search. Several words in one `Prefix` must be adjacent and in order, and only the last is a prefix.

The vector metrics are `orm.Cosine` (the usual choice for normalized embeddings), `orm.L2` (Euclidean), `orm.L1` (Manhattan), and `orm.Hamming` (bit vectors). `orm.Metric`, `search.Metric` and `dialect.VectorMetric` are one type, so `search.Cosine` and `orm.Cosine` are the same value. A declared index (`orm.VectorIndex`, or a `vec:` tag without `metric`) defaults to `orm.Cosine`. The low-level `search.NewVector` and `search.OpenVector` take the metric as an argument, where the zero value is `search.L2`.

The other index options are typed too: `WithDetail` takes `orm.FTSDetailFull` (the default), `orm.FTSDetailColumn` or `orm.FTSDetailNone`; `WithEncoding` takes `orm.VectorEncodingFloat32` (the default), `orm.VectorEncodingInt8` or `orm.VectorEncodingBit`; the `Content` field holds an `orm.FTSContent`, and a declared index supports only `orm.FTSContentExternal`, its zero value. A tag's `detail` and `encoding` values parse into the same constants.

## Low-level building blocks

When you manage the index lifecycle yourself — no model, or a sidecar you provision and backfill on your own schedule — the constructors give you direct handles. `NewVector` and `NewFullText` create (idempotently) or open a sidecar; `Add` upserts a row keyed by your primary key; `Search` returns ranked keys and `Fetch` fetches the model rows in that order.

```go
v, _ := search.NewVector(ctx, db, "doc_vecs", dim, search.Cosine)
v.Add(ctx, doc.ID, embedding)                  // []float32; re-adding a key replaces it
keys, _ := v.Search(ctx, queryEmbedding, 5)    // 5 nearest keys, nearest first
docs, _ := search.Fetch[Doc](ctx, db, keys)    // rows in ranked order

f, _ := search.NewFullText(ctx, db, "doc_fts")
f.Add(ctx, doc.ID, doc.Title+" "+doc.Body)
keys, _ = f.Search(ctx, search.Term("rocket"), 5)
```

`SearchScored` reports each vector neighbor's raw distance (smaller is nearer), and `search.Hybrid` fuses an explicit `Vector` and `FullText` with reciprocal rank fusion — the same fusion the searcher's `.Hybrid` runs, on handles you hold yourself. `Hybrid` takes optional `search.FusionOption` knobs: `search.WithFusionK` (the RRF damping constant) and `search.WithFusionWeights` (weighting the vector and full-text rankings, in that order).

`OpenVector` and `OpenFullText` attach to an already-provisioned sidecar (the shape `AutoMigrate` creates) without re-creating it — the read-path counterparts to the `New*` constructors. `OpenVector` reads `float32` sidecars only; search an `int8` or `bit` index through `search.For[T]`, which uses each declared index's own encoding.

## Dropping down to SQL

When a search needs SQL the typed searcher doesn't build — a join to your table, an extra filter, snippets or highlights — let gosqlite's `fts` and `vec` packages write the statement and run it with `query.Raw`. `sqlite.Native` hands you the in-process `*gosqlite.DB`; open the sidecar `AutoMigrate` provisioned (`<table>_fts` with the indexed columns, `<table>_vec` with the declared dimension and metric) and ask it for SQL. Both statements select the sidecar's `rowid`, which is the model's primary key, and use the `?` placeholders SQLite expects.

```go
import (
	"gosqlite.org/fts"
	"gosqlite.org/vec"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/query"
)

g, ok := sqlite.Native(db) // false for a remote or non-SQLite session
if !ok {
	return errors.New("not an in-process SQLite database")
}

idx, err := fts.Open[int64, string](g.DB, "articles_fts", "title", "body")
if err != nil {
	return err
}
q, args, err := idx.SearchSQL(fts.Term("rocket"),
	fts.WithJoin("JOIN articles ON articles.id = articles_fts.rowid"),
	fts.WithFilter("articles.tenant = ?", tenant),
	fts.WithLimit(10),
)
if err != nil {
	return err
}
type hit struct {
	ID    int64  `db:"rowid"`
	Title string `db:"title"`
}
hits, err := query.Raw[hit](ctx, db, q, args...)

tbl, err := vec.Open(g.DB, "articles_vec", 384, vec.Options{Metric: vec.Cosine})
if err != nil {
	return err
}
q, args, err = tbl.KNNSQL(queryVec, 5,
	vec.WithSelect("articles.title"),
	vec.WithJoin("JOIN articles ON articles.id = articles_vec.rowid"),
)
if err != nil {
	return err
}
type near struct {
	ID       int64   `db:"rowid"`
	Distance float64 `db:"distance"`
	Title    string  `db:"title"`
}
nearest, err := query.Raw[near](ctx, db, q, args...)
```

A `vec.WithFilter` must be one vec0 applies while it searches, such as a comparison on a metadata or partition column, or `rowid IN (…)` with two or more keys; any other filter fails the query. See the [`fts`](https://pkg.go.dev/gosqlite.org/fts) and [`vec`](https://pkg.go.dev/gosqlite.org/vec) package docs for the other options (`WithSnippet`, `WithHighlight`, `WithRanking`, `WithOrderBy`). This path needs the database opened in-process; over a remote handle, use `search.For[T]`.

## The MATCH operator in a composed query

The typed searcher above returns *ranked* models. When you instead want the SQLite `MATCH` operator as a plain predicate — to filter an FTS5, spellfix1, or sqlite-vec virtual table inside an ordinary `query.Select` / `orm.Repo` chain, composed with `OrderBy`/`Limit`/other filters — use `query.Match(col, q)`. It is feature-gated on `dialect.FeatMatch`, so it is rejected at build time on a non-SQLite backend rather than emitting unsupported SQL.

```go
hit, err := orm.NewRepo[Vocab](db).
	Filter(query.Match(query.Col[string]("word"), term), query.Col[int]("scope").Le(2)).
	OrderBy(query.Asc(query.Col[int]("distance"))).
	First(ctx)
```

Reach for `query.Match` when you want the operator inside your own query; reach for `search.For[T]` when you want ranked results.

## Fuzzy correction with spellfix1

gosqlite's spellfix1 extension provides "did you mean…" spelling correction over a word list. A spellfix1 vocabulary is a *global* table, not a per-model sidecar like FTS5/vec0, so it isn't declared on a model — instead `search.NewSpellfix` gives you a typed handle that creates it, populates it, and corrects terms, with no hand-written SQL:

```go
import "liteorm.org/dialect/sqlite/search"

sf, _ := search.NewSpellfix(ctx, db, "vocab")       // creates the vtab (idempotent)
_ = sf.Add(ctx, "kennedy", "jefferson", "lincoln")  // one transaction; duplicates ignored

hits, _ := sf.Correct(ctx, "kenedy", search.WithCorrectLimit(3)) // nearest first, by edit distance
// hits[0].Word == "kennedy", hits[0].Distance > 0
```

`Correct` returns `[]Correction{Word, Distance, Score, MatchLen}`, bounded by `WithCorrectDistance(n)` / `WithCorrectLimit(n)`; `Size` reports the distinct word count, `Drop` removes the vocabulary, and `OpenSpellfix` attaches to an existing one. Importing the `search` package registers the spellfix1 module, so the handle works with no extra wiring.

To instead fold a vocabulary match into a *larger* query — joining it against other tables, or adding filters — `query.Match(query.Col[string]("word"), term)` works against the vtab directly (bind a model to the vocab table and `OrderBy(query.Asc(query.Col[int]("distance")))`), the same way you'd use any other predicate.

## Regular-expression filters

Beyond the search sidecars, the SQLite backend matches RE2 regular expressions through gosqlite's globally registered `REGEXP` operator. Blank-import `gosqlite.org/ext/regexp/auto` to register it, then filter with `sqlite.Regexp(col, pattern)`, a typed predicate on a `query.Column[string]` that composes with `And`, `Or`, `Not` and the other column predicates. When the pattern is left-anchored (`^…`) it also requires the `GLOB` prefix the pattern implies, so SQLite can range-scan an index on the column and run the regex only on the rows in that range; an unanchored pattern is a plain `REGEXP` filter. The predicate is gated on `dialect.FeatRegexp`, so a query on another backend fails when it is built.

```go
docs, err := query.Select[Doc](db).
	Filter(sqlite.Regexp(query.Col[string]("title"), `^Intro to .* with Go$`)).
	All(ctx)
```

## See also

- `examples/search` — the declarative path and the low-level building blocks, end to end.
- [SQLite changeset](sqlite-changeset.md) — the other SQLite-only extension.
- [Remote SQLite (quicSQL)](quicsql.md#remote-feature-scope) — which search calls work over a remote database.
- [Backends reference](../reference/backends.md) — the SQLite backend, how to open it, and at-rest encryption.
- Full API: [`liteorm.org/dialect/sqlite/search`](https://pkg.go.dev/liteorm.org/dialect/sqlite/search) and [`liteorm.org/dialect/sqlite`](https://pkg.go.dev/liteorm.org/dialect/sqlite).
