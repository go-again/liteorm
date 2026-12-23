// Package search adds vector (sqlite-vec), full-text (FTS5), and hybrid
// (reciprocal-rank-fusion) search to liteorm's SQLite backend, over the typed
// surface of the sibling driver gosqlite.org. It is SQLite-specific and
// capability-gated: the typed searches ([For]) take any SQLite session — the
// database opened by liteorm.org/dialect/sqlite, a transaction or pinned
// connection on it, or a remote quicSQL handle — and the low-level constructors
// need the database opened in-process. Both return
// [sqlite.ErrUnsupportedBackend] for a session on any other dialect. Every
// search takes a result count k, which must be positive.
//
// Indexes are keyed by your model's primary key — the canonical recipe is "your
// table owns the rows, the sidecar index owns the embeddings/terms, the primary
// key ties them together." A full-text index needs an integer primary key (FTS5
// is keyed by the rowid); a vector index also accepts a single-column
// non-integer key, such as a string. The low-level Vector and FullText types are
// keyed by int64. A search returns ranked keys (or scored
// keys); Fetch fetches the model rows by key, preserving rank order. Hybrid runs
// a vector KNN and a full-text query and fuses the two rankings with
// reciprocal-rank-fusion.
package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gosqlite.org/fts"
	"gosqlite.org/fusion"
	"gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// Metric is a vector distance function; it is [dialect.VectorMetric], the type
// orm.Metric also names. Cosine is the usual choice for normalized text
// embeddings; L2 is the zero value; L1 is Manhattan; Hamming applies to bit
// vectors.
type Metric = dialect.VectorMetric

const (
	// L2 is Euclidean distance.
	L2 = dialect.VectorMetricL2
	// Cosine is cosine distance.
	Cosine = dialect.VectorMetricCosine
	// L1 is Manhattan distance.
	L1 = dialect.VectorMetricL1
	// Hamming is bit-vector Hamming distance.
	Hamming = dialect.VectorMetricHamming
)

// vecMetrics maps each Metric to its gosqlite/vec form, which spells L1 as Dot.
var vecMetrics = map[Metric]vec.Metric{L2: vec.L2, Cosine: vec.Cosine, L1: vec.Dot, Hamming: vec.Hamming}

// vecMetric converts m to its gosqlite/vec form; a value outside the set is an
// error.
func vecMetric(m Metric) (vec.Metric, error) {
	vm, ok := vecMetrics[m]
	if !ok {
		return 0, fmt.Errorf("search: unknown vector metric %v", m)
	}
	return vm, nil
}

// Scored is one ranked result: a model primary key and its score. For Vector
// the score is the raw distance (smaller is nearer); for Hybrid it is the
// reciprocal-rank-fusion score (larger is better). Each search documents which.
type Scored struct {
	Key   int64   // the model's primary key
	Score float64 // Vector: distance, smaller is nearer; Hybrid: fused score, larger is better
}

// Vector is a sqlite-vec virtual table of fixed-dimension embeddings, keyed by
// your model's int64 primary key (stored as the vec rowid).
type Vector struct {
	tbl *vec.Table
	db  *sql.DB
}

// NewVector creates (idempotently — CREATE VIRTUAL TABLE IF NOT EXISTS) or opens
// a sqlite-vec table of the given dimension and distance metric.
func NewVector(ctx context.Context, sess liteorm.Session, name string, dim int, metric Metric) (*Vector, error) {
	g, ok := sqlite.Native(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedBackend
	}
	vm, err := vecMetric(metric)
	if err != nil {
		return nil, err
	}
	tbl, err := vec.Create(ctx, g.DB, name, dim, vec.Options{Metric: vm})
	if err != nil {
		return nil, err
	}
	return &Vector{tbl: tbl, db: g.DB}, nil
}

// Add upserts the embedding for a model key. Re-adding the same key replaces it:
// the old entry is deleted and the new one inserted in one transaction, so a
// failed Add leaves the key's previous embedding in place. The embedding must
// have the index's dimension.
func (v *Vector) Add(ctx context.Context, key int64, embedding []float32) error {
	if len(embedding) != v.tbl.Dim() {
		return fmt.Errorf("search: embedding length %d does not match vector index %q dimension %d", len(embedding), v.tbl.Name(), v.tbl.Dim())
	}
	spec := dialect.SearchSpec{
		Kind:     dialect.SearchVector,
		Name:     v.tbl.Name(),
		PKType:   "int64",
		Dim:      v.tbl.Dim(),
		Encoding: dialect.VectorEncodingFloat32,
	}
	stmts, err := sqlgen.SQLite.(dialect.SearchRowSyncer).UpsertSearchRowSQL(spec, key, embedding)
	if err != nil {
		return err
	}
	return execInTx(ctx, v.db, stmts)
}

// execInTx runs stmts in one transaction on db, committing them together or not
// at all.
func execInTx(ctx context.Context, db *sql.DB, stmts []dialect.SearchStmt) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	for _, st := range stmts {
		if _, err = tx.ExecContext(ctx, st.SQL, st.Args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Search returns the k nearest model keys to the query embedding, nearest first.
// k must be positive.
func (v *Vector) Search(ctx context.Context, query []float32, k int) ([]int64, error) {
	scored, err := v.SearchScored(ctx, query, k)
	if err != nil {
		return nil, err
	}
	return keys(scored), nil
}

// SearchScored is Search but also reports each neighbour's raw distance (smaller
// is nearer).
func (v *Vector) SearchScored(ctx context.Context, query []float32, k int) ([]Scored, error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	ns, err := v.tbl.KNNSlice(ctx, query, k)
	if err != nil {
		return nil, err
	}
	out := make([]Scored, len(ns))
	for i, n := range ns {
		out[i] = Scored{Key: n.Rowid, Score: n.Distance}
	}
	return out, nil
}

// FullText is an FTS5 index over a single text column, keyed by your model's
// int64 primary key.
type FullText struct {
	idx *fts.Index[int64, string]
}

// NewFullText creates (idempotently) or opens an FTS5 index. The default
// unicode61 tokenizer and BM25 ranking are used.
func NewFullText(ctx context.Context, sess liteorm.Session, name string) (*FullText, error) {
	g, ok := sqlite.Native(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedBackend
	}
	idx, err := fts.New[int64, string](ctx, g.DB, name, fts.Options{})
	if err != nil {
		return nil, err
	}
	return &FullText{idx: idx}, nil
}

// Add indexes text under a model key. Re-adding the same key replaces it.
func (f *FullText) Add(ctx context.Context, key int64, text string) error {
	return f.idx.Insert(ctx, fts.Attr[int64, string]{Key: key, Value: text})
}

// Search returns up to k model keys matching the query, best (BM25) rank first.
// k must be positive; only the k best hits are read from the index.
func (f *FullText) Search(ctx context.Context, q Query, k int) ([]int64, error) {
	scored, err := f.SearchScored(ctx, q, k)
	if err != nil {
		return nil, err
	}
	return keys(scored), nil
}

// Hybrid runs a vector KNN and a full-text query, then fuses the two rankings
// with reciprocal rank fusion (RRF). The result is ordered by descending fusion
// score (larger is better) and capped at k, which must be positive. RRF lets a key that ranks well in
// either modality surface, while one that ranks well in both surfaces highest —
// without tuning a brittle score-scale blend.
func Hybrid(ctx context.Context, v *Vector, f *FullText, embedding []float32, q Query, k int, opts ...FusionOption) ([]Scored, error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	vs, err := v.SearchScored(ctx, embedding, k)
	if err != nil {
		return nil, err
	}
	fs, err := f.SearchScored(ctx, q, k)
	if err != nil {
		return nil, err
	}
	fused, err := fuseRRF(scoredKeys(vs), scoredKeys(fs), k, opts)
	if err != nil {
		return nil, err
	}
	out := make([]Scored, len(fused))
	for i, r := range fused {
		out[i] = Scored{Key: r.key.(int64), Score: r.score} // both rankings are int64-keyed
	}
	return out, nil
}

// fuseRRF fuses a vector and a full-text ranking (each in rank order) with
// reciprocal rank fusion, capped at k, by descending fusion score. It is the one
// fusion every Hybrid search runs.
func fuseRRF(vector, fullText []scoredKey, k int, opts []FusionOption) ([]scoredKey, error) {
	fused, err := fusion.RRF2(rankedKeys(vector), rankedKeys(fullText), append([]FusionOption{fusion.WithLimit(k)}, opts...)...)
	if err != nil {
		return nil, err
	}
	out := make([]scoredKey, len(fused))
	for i, r := range fused {
		out[i] = scoredKey{key: r.Key, score: r.Score}
	}
	return out, nil
}

// rankedKeys is the key column of a ranking, in rank order.
func rankedKeys(items []scoredKey) []any {
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = it.key
	}
	return out
}

// FusionOption tunes reciprocal rank fusion (WithK, WithWeights).
type FusionOption = fusion.Option

// WithK overrides the RRF damping constant (default 60).
func WithK(k float64) FusionOption { return fusion.WithK(k) }

// WithWeights weights the vector and full-text rankings, in that order.
func WithWeights(weights ...float64) FusionOption { return fusion.WithWeights(weights...) }

// Fetch fetches model rows of type T by primary key, preserving the ranked order
// of the supplied keys. Missing keys are skipped. T must be a model the query
// front-end can address (a TableName and an int64 primary key). It issues one
// Get per key, which is the right shape for the small top-k slices search
// returns.
func Fetch[T any](ctx context.Context, sess liteorm.Session, keys []int64) ([]T, error) {
	repo := query.NewRepo[T](sess)
	out := make([]T, 0, len(keys))
	for _, key := range keys {
		row, err := repo.Get(ctx, key)
		if errors.Is(err, liteorm.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// FetchScored is Fetch over the keys of a scored result set (Vector.SearchScored
// or Hybrid), preserving order.
func FetchScored[T any](ctx context.Context, sess liteorm.Session, scored []Scored) ([]T, error) {
	return Fetch[T](ctx, sess, keys(scored))
}

// checkK rejects a non-positive result count, the same way on every search path.
func checkK(k int) error {
	if k <= 0 {
		return fmt.Errorf("search: k must be positive, got %d", k)
	}
	return nil
}

func keys(s []Scored) []int64 {
	out := make([]int64, len(s))
	for i, x := range s {
		out[i] = x.Key
	}
	return out
}

// Query is a full-text query for FullText and Hybrid, built with Term, Phrase,
// Prefix, And, Or, Not, Near, InColumn and RawQuery. Each builder escapes what
// it is given except RawQuery; the query is bound as a parameter, never
// spliced into SQL.
type Query = fts.Query

// Term matches one token; FTS5 syntax characters in s are matched literally.
func Term(s string) Query { return fts.Term(s) }

// Phrase matches the tokens adjacent and in order.
func Phrase(tokens ...string) Query { return fts.Phrase(tokens...) }

// Prefix matches any token that begins with s; FTS5 syntax characters in s are
// matched literally. When s holds several words they must be adjacent and in
// order, and the last is the prefix: "quick br" matches "quick brown". An s
// with no word in it matches nothing.
func Prefix(s string) Query { return prefix(s) }

// prefix renders FTS5's quoted prefix form, "s"*.
type prefix string

func (p prefix) Build() string {
	if p == "" {
		return `""` // FTS5 has no empty prefix; an empty string matches nothing
	}
	return fts.Term(string(p)).Build() + "*"
}

// And matches the documents every query matches.
func And(qs ...Query) Query { return fts.And(qs...) }

// Or matches the documents any query matches.
func Or(qs ...Query) Query { return fts.Or(qs...) }

// Not matches the documents positive matches and no negative matches.
func Not(positive Query, negatives ...Query) Query { return fts.Not(positive, negatives...) }

// Near matches the terms within distance tokens of each other, in any order; a
// distance of 0 or less is FTS5's default of 10.
func Near(distance int, terms ...string) Query { return fts.Near(distance, terms...) }

// InColumn limits q to one indexed column. name is written into the FTS5
// expression unquoted, so it must be a plain column name, never input.
func InColumn(name string, q Query) Query { return fts.Column(name, q) }

// RawQuery passes s through as FTS5 query syntax, unescaped.
func RawQuery(s string) Query { return fts.Raw(s) }
