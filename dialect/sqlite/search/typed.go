package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"gosqlite.org/fts"
	"gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// Hit is one search result: the loaded model and its relevance score.
type Hit[T any] struct {
	Model T
	// Score's meaning depends on the search: vector distance (smaller is nearer)
	// for Vector, BM25 rank for FullText, and the reciprocal-rank-fusion score
	// (larger is better) for Hybrid.
	Score float64
}

// Searcher runs schema-aware searches for model T against its declared indexes,
// returning loaded models in ranked order. Build one with [For].
type Searcher[T any] struct {
	sess  liteorm.Session
	field string // optional: which field's index to use when a model declares >1 of a kind
}

// For begins a search for model T over sess. The sidecar tables, dimension,
// metric, and columns all come from T's declared search indexes:
//
//	hits, err := search.For[Article](db).Vector(ctx, queryVec, 5)
func For[T any](sess liteorm.Session) *Searcher[T] { return &Searcher[T]{sess: sess} }

// Field selects which index to use when the model declares more than one of the
// same kind, naming the model field the index covers. Returns a new Searcher.
func (s *Searcher[T]) Field(name string) *Searcher[T] { c := *s; c.field = name; return &c }

// Vector runs a nearest-neighbour search over T's vector index, nearest first.
// Soft-deleted models are excluded.
func (s *Searcher[T]) Vector(ctx context.Context, query []float32, k int) ([]Hit[T], error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	spec, err := targetSpec[T](dialect.SearchVector, "vector", s.field)
	if err != nil {
		return nil, err
	}
	sc, err := scorerFor(s.sess)
	if err != nil {
		return nil, err
	}
	items, err := sc.vector(ctx, spec, query, k)
	if err != nil {
		return nil, err
	}
	return loadHits[T](ctx, s.sess, items)
}

// FullText runs a full-text search over T's FTS index, best (BM25) rank first.
// Soft-deleted models are excluded.
func (s *Searcher[T]) FullText(ctx context.Context, q Query, k int) ([]Hit[T], error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	spec, err := targetSpec[T](dialect.SearchFullText, "full-text", s.field)
	if err != nil {
		return nil, err
	}
	sc, err := scorerFor(s.sess)
	if err != nil {
		return nil, err
	}
	items, err := sc.fullText(ctx, spec, q, k)
	if err != nil {
		return nil, err
	}
	return loadHits[T](ctx, s.sess, items)
}

// Hybrid runs a vector and a full-text search over T's indexes and fuses the
// rankings with reciprocal rank fusion (larger score is better). Soft-deleted
// models are excluded. The RRF tuning options (WithK, WithWeights) pass via fuse.
//
// Field picks the index of each kind that covers the named field. When the field
// is covered by an index of one kind only, the other kind uses its index if T
// declares exactly one of that kind; more than one is ambiguous and an error.
func (s *Searcher[T]) Hybrid(ctx context.Context, query []float32, q Query, k int, fuse ...FusionOption) ([]Hit[T], error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	vspec, fspec, err := hybridSpecs[T](s.field)
	if err != nil {
		return nil, err
	}
	sc, err := scorerFor(s.sess)
	if err != nil {
		return nil, err
	}
	vItems, err := sc.vector(ctx, vspec, query, k)
	if err != nil {
		return nil, err
	}
	fItems, err := sc.fullText(ctx, fspec, q, k)
	if err != nil {
		return nil, err
	}
	fused, err := fuseRRF(vItems, fItems, k, fuse)
	if err != nil {
		return nil, err
	}
	return loadHits[T](ctx, s.sess, fused)
}

// scorer runs the ranked lookup of a declared index and returns its (key, score)
// pairs in rank order: a vector KNN by distance, a full-text MATCH by BM25 rank.
// Each search picks one with scorerFor.
type scorer interface {
	vector(ctx context.Context, spec dialect.SearchSpec, query []float32, k int) ([]scoredKey, error)
	fullText(ctx context.Context, spec dialect.SearchSpec, q Query, k int) ([]scoredKey, error)
}

// scorerFor selects the read path for sess. A database opened in-process by
// dialect/sqlite uses the native vec/fts handles. Any other SQLite session — a
// remote quicSQL handle, a transaction, a pinned connection — runs the searches
// as SQL through the session. A session on another dialect has no vec0/fts5
// sidecars and returns sqlite.ErrUnsupportedBackend.
func scorerFor(sess liteorm.Session) (scorer, error) {
	if g, ok := sqlite.Conn(sess); ok {
		return localScorer{db: g.DB}, nil
	}
	if sess.Dialect() != sqlgen.SQLite {
		return nil, sqlite.ErrUnsupportedBackend
	}
	return sqlScorer{sess: sess}, nil
}

// localScorer searches through the native gosqlite vec/fts handles of a
// database opened in-process.
type localScorer struct{ db *sql.DB }

// vector attaches to the vec0 sidecar with the index's metric and encoding, so
// the query vector is bound in the form the column holds. A rowid-keyed sidecar
// yields int64 keys; one keyed by a non-integer primary key names its key
// column after that key, as it was provisioned, and yields string keys.
func (l localScorer) vector(ctx context.Context, spec dialect.SearchSpec, query []float32, k int) ([]scoredKey, error) {
	opts, err := vectorOptions(spec)
	if err != nil {
		return nil, err
	}
	if !spec.RowidKeyed() {
		tbl, err := vec.OpenKeyed[string](l.db, spec.Name, spec.Dim, opts, vec.WithKeyColumn(spec.PKColumn))
		if err != nil {
			return nil, err
		}
		ns, err := tbl.KNNSlice(ctx, query, k)
		if err != nil {
			return nil, err
		}
		items := make([]scoredKey, len(ns))
		for i, n := range ns {
			items[i] = scoredKey{key: n.Key, score: n.Distance}
		}
		return items, nil
	}
	tbl, err := vec.Open(l.db, spec.Name, spec.Dim, opts)
	if err != nil {
		return nil, err
	}
	scored, err := (&Vector{tbl: tbl, db: l.db}).SearchScored(ctx, query, k)
	if err != nil {
		return nil, err
	}
	return scoredKeys(scored), nil
}

// fullText attaches to the external-content FTS5 sidecar over the index's
// columns.
func (l localScorer) fullText(ctx context.Context, spec dialect.SearchSpec, q Query, k int) ([]scoredKey, error) {
	idx, err := fts.Open[int64, string](l.db, spec.Name, spec.Columns...)
	if err != nil {
		return nil, err
	}
	scored, err := (&FullText{idx: idx}).SearchScored(ctx, q, k)
	if err != nil {
		return nil, err
	}
	return scoredKeys(scored), nil
}

// OpenVector attaches to an existing float32 vec0 sidecar (no CREATE), the shape
// NewVector creates — its read-path counterpart. Searches through For use each
// declared index's own metric and encoding (float32, int8 or bit).
func OpenVector(sess liteorm.Session, name string, dim int, metric Metric) (*Vector, error) {
	g, ok := sqlite.Conn(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedBackend
	}
	vm, err := vecMetric(metric)
	if err != nil {
		return nil, err
	}
	tbl, err := vec.Open(g.DB, name, dim, vec.Options{Metric: vm})
	if err != nil {
		return nil, err
	}
	return &Vector{tbl: tbl, db: g.DB}, nil
}

// vectorOptions is the gosqlite/vec configuration of a declared vector index:
// its distance metric, and the encoding a query vector is bound in (JSON text
// for a float column; an int8 or bit column quantizes the JSON vector in SQL).
// It is the one place a spec's metric and encoding are converted; a value
// outside its set is an error.
func vectorOptions(spec dialect.SearchSpec) (vec.Options, error) {
	var o vec.Options
	var ok bool
	if o.Metric, ok = vecMetrics[spec.Metric]; !ok {
		return o, fmt.Errorf("search: vector index %q has unknown metric %v", spec.Name, spec.Metric)
	}
	if o.Encoding, ok = vecEncodings[spec.Encoding]; !ok {
		return o, fmt.Errorf("search: vector index %q has unknown encoding %v", spec.Name, spec.Encoding)
	}
	return o, nil
}

// vecEncodings maps each dialect encoding to the gosqlite/vec form a query
// vector is bound in.
var vecEncodings = map[dialect.VectorEncoding]vec.Encoding{
	dialect.VectorEncodingFloat32: vec.JSON,
	dialect.VectorEncodingInt8:    vec.Int8,
	dialect.VectorEncodingBit:     vec.Bit,
}

// OpenFullText attaches to an existing FTS5 sidecar (no CREATE) given its indexed
// columns — the read-path counterpart to NewFullText for the external-content
// tables AutoMigrate provisions.
func OpenFullText(sess liteorm.Session, name string, cols ...string) (*FullText, error) {
	g, ok := sqlite.Conn(sess)
	if !ok {
		return nil, sqlite.ErrUnsupportedBackend
	}
	idx, err := fts.Open[int64, string](g.DB, name, cols...)
	if err != nil {
		return nil, err
	}
	return &FullText{idx: idx}, nil
}

// SearchScored runs a full-text query and returns each matching key with its BM25
// rank (the scored counterpart of [FullText.Search]).
func (f *FullText) SearchScored(ctx context.Context, q Query, k int) ([]Scored, error) {
	if err := checkK(k); err != nil {
		return nil, err
	}
	hits, err := f.idx.SearchSlice(ctx, q, fts.WithRanking(), fts.WithLimit(k))
	if err != nil {
		return nil, err
	}
	out := make([]Scored, len(hits))
	for i, h := range hits {
		out[i] = Scored{Key: h.Key, Score: h.Rank}
	}
	return out, nil
}

// scoredKey is a ranked primary key (int64 or string) with its score.
type scoredKey struct {
	key   any
	score float64
}

func scoredKeys(s []Scored) []scoredKey {
	out := make([]scoredKey, len(s))
	for i, x := range s {
		out[i] = scoredKey{key: x.Key, score: x.Score}
	}
	return out
}

// loadHits hydrates each scored key's model through the orm Repo (so soft-deleted
// rows are excluded and scopes apply), preserving rank order; missing rows are
// skipped. It fetches every hit in ONE query via GetByKeys rather than one Get per
// key — over a remote quicSQL session the per-key form is k network round-trips.
// Keys are int64 or string.
func loadHits[T any](ctx context.Context, sess liteorm.Session, items []scoredKey) ([]Hit[T], error) {
	if len(items) == 0 {
		return nil, nil
	}
	keys := make([]any, len(items))
	for i, it := range items {
		keys[i] = it.key
	}
	rows, err := orm.NewRepo[T](sess).GetByKeys(ctx, keys...)
	if err != nil {
		return nil, err
	}
	// Index rows by primary key so scores re-attach in rank order. fmt.Sprint keys
	// by value, independent of the PK's Go integer width.
	byKey := make(map[string]*T, len(rows))
	for i := range rows {
		if pk, ok := scan.PrimaryKeyValue(&rows[i]); ok {
			byKey[fmt.Sprint(pk)] = &rows[i]
		}
	}
	out := make([]Hit[T], 0, len(items))
	for _, it := range items {
		if row, ok := byKey[fmt.Sprint(it.key)]; ok {
			out = append(out, Hit[T]{Model: *row, Score: it.score})
		}
	}
	return out, nil
}

// errNoIndex reports that no index of the requested kind matched.
var errNoIndex = errors.New("search: no matching index")

// targetSpec resolves the one search spec of the given kind for T, using the
// optional field name to disambiguate when the model declares more than one.
func targetSpec[T any](kind dialect.SearchKind, label, field string) (dialect.SearchSpec, error) {
	s, err := orm.SchemaOf[T]()
	if err != nil {
		return dialect.SearchSpec{}, err
	}
	specs, err := orm.SearchSpecs[T]() // index-aligned with s.SearchIndexes
	if err != nil {
		return dialect.SearchSpec{}, err
	}
	var found *dialect.SearchSpec
	for i, ix := range s.SearchIndexes {
		if ix.Kind != kind {
			continue
		}
		if field != "" && !slices.Contains(ix.Fields, field) {
			continue
		}
		if found != nil {
			return dialect.SearchSpec{}, fmt.Errorf("search: %T declares more than one %s index; use Field(...) to choose", *new(T), label)
		}
		sp := specs[i]
		found = &sp
	}
	if found == nil {
		if field != "" {
			return dialect.SearchSpec{}, fmt.Errorf("%w: %T has no %s index on field %q", errNoIndex, *new(T), label, field)
		}
		return dialect.SearchSpec{}, fmt.Errorf("%w: %T has no %s index", errNoIndex, *new(T), label)
	}
	return *found, nil
}

// hybridSpecs resolves the vector and full-text specs for a Hybrid search. With
// a field, each kind takes its index covering that field; a kind with no such
// index falls back to its only index (still an error if it has several). The
// field must be covered by at least one of the two kinds.
func hybridSpecs[T any](field string) (vspec, fspec dialect.SearchSpec, err error) {
	vspec, verr := targetSpec[T](dialect.SearchVector, "vector", field)
	fspec, ferr := targetSpec[T](dialect.SearchFullText, "full-text", field)
	if field != "" {
		vmiss, fmiss := errors.Is(verr, errNoIndex), errors.Is(ferr, errNoIndex)
		if vmiss && fmiss {
			return vspec, fspec, fmt.Errorf("search: %T has no vector or full-text index on field %q", *new(T), field)
		}
		if vmiss {
			vspec, verr = targetSpec[T](dialect.SearchVector, "vector", "")
		}
		if fmiss {
			fspec, ferr = targetSpec[T](dialect.SearchFullText, "full-text", "")
		}
	}
	if verr != nil {
		return vspec, fspec, verr
	}
	return vspec, fspec, ferr
}
