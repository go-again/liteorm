package orm

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
)

// SyncMode chooses how a sidecar index is kept current with its base table.
type SyncMode int

const (
	// SyncAuto lets the backend pick: triggers for full-text (the indexed text
	// already lives on the base table, so it is free and catches every write) and
	// for a vector whose embedding is a stored column, hooks for a vector whose
	// embedding is sidecar-only (orm:"-", not duplicated on the base table).
	SyncAuto SyncMode = iota
	// SyncTriggers keeps the sidecar current with SQL triggers, so bulk and raw
	// (non-ORM) writes stay in sync. A vector index in trigger mode stores the
	// embedding as a column on the base table.
	SyncTriggers
	// SyncHooks keeps the sidecar current from the ORM write path only (no base
	// column duplication for vectors); writes that bypass the ORM are not indexed.
	// When the embedding is a column all the same, the index follows it: a write that
	// leaves the column out leaves the index alone, and a NULL has no entry.
	// It applies to vector indexes only: a full-text index declared with hook
	// sync fails schema resolution.
	SyncHooks
)

// syncModeTokens are the SyncMode tag tokens, indexed by mode: auto, then the
// dialect's search sync tokens for triggers and hooks.
var syncModeTokens = []string{
	SyncAuto:     "auto",
	SyncTriggers: dialect.SearchSyncTriggers.String(),
	SyncHooks:    dialect.SearchSyncHooks.String(),
}

// String returns the sync token used in a search tag's sync key: "auto",
// "triggers" or "hooks".
func (m SyncMode) String() string {
	if m >= 0 && int(m) < len(syncModeTokens) {
		return syncModeTokens[m]
	}
	return "SyncMode(" + strconv.Itoa(int(m)) + ")"
}

// Metric is a vector index's distance function; it is [dialect.VectorMetric],
// so a value passes to the dialect layer unchanged.
type Metric = dialect.VectorMetric

const (
	// L2 is Euclidean distance (the vec0 default).
	L2 = dialect.VectorMetricL2
	// Cosine is cosine distance — the usual choice for normalized embeddings.
	Cosine = dialect.VectorMetricCosine
	// L1 is Manhattan distance.
	L1 = dialect.VectorMetricL1
	// Hamming is bit-vector Hamming distance.
	Hamming = dialect.VectorMetricHamming
)

// FTSDetail is a full-text index's FTS5 detail level; it is [dialect.FTSDetail].
type FTSDetail = dialect.FTSDetail

const (
	// FTSDetailFull stores every token position (the default).
	FTSDetailFull = dialect.FTSDetailFull
	// FTSDetailColumn stores which columns hold each token, not positions.
	FTSDetailColumn = dialect.FTSDetailColumn
	// FTSDetailNone stores only which rows hold each token.
	FTSDetailNone = dialect.FTSDetailNone
)

// FTSContent is a full-text index's FTS5 content mode; it is
// [dialect.FTSContent]. A declared index supports external content only.
type FTSContent = dialect.FTSContent

const (
	// FTSContentExternal reads the text from the base table by rowid (the default
	// and the only mode a declared index supports).
	FTSContentExternal = dialect.FTSContentExternal
	// FTSContentInTable stores a copy of the text in the sidecar itself.
	FTSContentInTable = dialect.FTSContentInTable
	// FTSContentless stores no text at all, only the index.
	FTSContentless = dialect.FTSContentless
)

// VectorEncoding is a vector index's storage encoding; it is
// [dialect.VectorEncoding].
type VectorEncoding = dialect.VectorEncoding

const (
	// VectorEncodingFloat32 stores 32-bit floats (the default).
	VectorEncodingFloat32 = dialect.VectorEncodingFloat32
	// VectorEncodingInt8 stores each component quantized to an 8-bit integer.
	VectorEncodingInt8 = dialect.VectorEncodingInt8
	// VectorEncodingBit stores one bit per component (its sign).
	VectorEncodingBit = dialect.VectorEncodingBit
)

// SearchIndex declares a search sidecar (full-text or vector) attached to a
// model. It is the single representation that both the struct-tag sugar and the
// SearchIndexes method lower into; the migrator, the sync layer, and the typed
// search helpers all read it. The zero value is not useful — construct one with
// [FullTextIndex] or [VectorIndex].
type SearchIndex struct {
	Kind dialect.SearchKind // full-text or vector
	// Name is the sidecar table name. Empty means the default: <table>_fts for a
	// full-text index, <table>_vec for a vector index. With more than one index of
	// the same kind on a model, give each an explicit name.
	Name string
	// Fields are the model's Go field names the index covers — the text columns
	// for a full-text index, the single embedding field for a vector index.
	Fields []string
	// Sync selects the synchronization strategy (see [SyncMode]).
	Sync SyncMode

	// Full-text options.
	Tokenizer string     // FTS5 tokenizer, e.g. "porter unicode61" (default "unicode61")
	Prefix    []int      // FTS5 prefix-index lengths
	Detail    FTSDetail  // FTS5 detail level (default FTSDetailFull)
	Content   FTSContent // FTS5 content mode: only FTSContentExternal (the default) is supported; any other mode is an error
	Weights   []float64  // per-column BM25 weights; len must equal len(Fields) when set

	// Vector options.
	Dim      int            // embedding dimension (required, > 0)
	Metric   Metric         // distance function (default Cosine)
	Encoding VectorEncoding // storage encoding (default VectorEncodingFloat32)
}

// FullTextIndex declares a full-text (FTS5) index over the named model fields. Refine
// it with the With* methods; for the common single-field case the defaults
// (unicode61 tokenizer, external content, trigger sync) are usually right.
func FullTextIndex(fields ...string) SearchIndex {
	return SearchIndex{Kind: dialect.SearchFullText, Fields: fields}
}

// VectorIndex declares a vector (sqlite-vec) index over the named embedding field
// with the given dimension. The default metric is [Cosine]; override with
// [SearchIndex.WithMetric].
func VectorIndex(field string, dim int) SearchIndex {
	return SearchIndex{Kind: dialect.SearchVector, Fields: []string{field}, Dim: dim, Metric: Cosine}
}

// WithName overrides the sidecar table name.
func (i SearchIndex) WithName(name string) SearchIndex { i.Name = name; return i }

// WithSync sets the synchronization strategy. A full-text index is always kept
// in sync by triggers, so SyncHooks on one is a schema error.
func (i SearchIndex) WithSync(m SyncMode) SearchIndex { i.Sync = m; return i }

// WithTokenizer sets the FTS5 tokenizer (full-text only).
func (i SearchIndex) WithTokenizer(t string) SearchIndex { i.Tokenizer = t; return i }

// WithPrefix sets FTS5 prefix-index lengths (full-text only).
func (i SearchIndex) WithPrefix(lengths ...int) SearchIndex { i.Prefix = lengths; return i }

// WithDetail sets the FTS5 detail level (full-text only).
func (i SearchIndex) WithDetail(d FTSDetail) SearchIndex { i.Detail = d; return i }

// WithWeights sets per-column BM25 weights; the count must match the field count
// (full-text only).
func (i SearchIndex) WithWeights(w ...float64) SearchIndex { i.Weights = w; return i }

// WithMetric sets the distance function (vector only).
func (i SearchIndex) WithMetric(m Metric) SearchIndex { i.Metric = m; return i }

// WithEncoding sets the vector storage encoding (vector only).
func (i SearchIndex) WithEncoding(e VectorEncoding) SearchIndex { i.Encoding = e; return i }

// validateSearchOptions checks that an index's typed options are inside their
// sets; an unknown value is an error naming the index's table. A full-text
// index supports external content only.
func validateSearchOptions(ix SearchIndex, table string) error {
	switch ix.Kind {
	case dialect.SearchVector:
		if _, err := dialect.ParseVectorMetric(ix.Metric.String()); err != nil {
			return fmt.Errorf("orm: vector index on %q: %w", table, err)
		}
		if _, err := dialect.ParseVectorEncoding(ix.Encoding.String()); err != nil {
			return fmt.Errorf("orm: vector index on %q: %w", table, err)
		}
	case dialect.SearchFullText:
		if ix.Content != FTSContentExternal {
			return fmt.Errorf("orm: full-text index on %q has content mode %q; only external content (the base table holds the text) is supported", table, ix.Content)
		}
		if _, err := dialect.ParseFTSDetail(ix.Detail.String()); err != nil {
			return fmt.Errorf("orm: full-text index on %q: %w", table, err)
		}
	}
	return nil
}

func parseMetric(s string) (Metric, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "cosine":
		return Cosine, nil
	case "l2", "euclidean":
		return L2, nil
	case "l1", "manhattan":
		return L1, nil
	case "hamming":
		return Hamming, nil
	}
	return 0, fmt.Errorf("unknown metric %q (want l2, cosine, l1, or hamming)", s)
}

// parseSyncMode returns the SyncMode whose String form is s, ignoring case and
// surrounding space; an empty s is SyncAuto.
func parseSyncMode(s string) (SyncMode, error) {
	tok := strings.ToLower(strings.TrimSpace(s))
	if tok == "" {
		return SyncAuto, nil
	}
	if i := slices.Index(syncModeTokens, tok); i >= 0 {
		return SyncMode(i), nil
	}
	return 0, fmt.Errorf("unknown sync mode %q (want %s)", s, strings.Join(syncModeTokens, ", "))
}

// SearchIndexer is the optional interface a model implements to declare its
// search indexes in typed Go rather than struct tags. Tag-declared and
// method-declared indexes are merged; on a sidecar-name collision the
// method-declared one replaces the tag-declared one. Two method-declared
// indexes resolving to the same sidecar name are an error: give one a distinct
// name with [SearchIndex.WithName].
type SearchIndexer interface {
	SearchIndexes() []SearchIndex
}

// resolveSearchIndexes collects a model's search indexes from struct tags and
// from the optional SearchIndexes method, validates them, fills default sidecar
// names, and returns the merged set. Returns nil (no error) for a model with no
// search indexes.
func resolveSearchIndexes(t reflect.Type, s *Schema) ([]SearchIndex, error) {
	valid := structFieldNames(t)

	tagged, err := searchIndexesFromTags(t, s.Table)
	if err != nil {
		return nil, err
	}

	var method []SearchIndex
	if v, ok := reflect.TypeAssert[SearchIndexer](reflect.New(t)); ok {
		method = v.SearchIndexes()
	}

	// Validate + default-name every index, keyed by sidecar name. The method's
	// indexes are applied last so they replace a tag's index of the same name.
	byName := map[string]SearchIndex{}
	fromMethod := map[string]SearchIndex{}
	order := []string{}
	add := func(ix SearchIndex, method bool) error {
		if err := validateSearchIndex(&ix, s.Table, valid); err != nil {
			return err
		}
		if _, dup := byName[ix.Name]; dup && !method {
			return fmt.Errorf("orm: model %s has two search indexes named %q — give each an explicit name", t.Name(), ix.Name)
		}
		if prev, dup := fromMethod[ix.Name]; dup {
			return fmt.Errorf("orm: model %s: SearchIndexes declares two indexes resolving to sidecar %q (%s and %s) — give one a distinct name with .WithName(...)",
				t.Name(), ix.Name, describeSearchIndex(prev), describeSearchIndex(ix))
		}
		if method {
			fromMethod[ix.Name] = ix
		}
		if _, seen := byName[ix.Name]; !seen {
			order = append(order, ix.Name)
		}
		byName[ix.Name] = ix
		return nil
	}
	for _, ix := range tagged {
		if err := add(ix, false); err != nil {
			return nil, err
		}
	}
	for _, ix := range method {
		if err := add(ix, true); err != nil {
			return nil, err
		}
	}
	if len(order) == 0 {
		return nil, nil
	}
	out := make([]SearchIndex, 0, len(order))
	for _, name := range order {
		out = append(out, byName[name])
	}
	return out, nil
}

// describeSearchIndex names an index by kind and fields, e.g. "full-text [Title Body]".
func describeSearchIndex(ix SearchIndex) string {
	kind := "full-text"
	if ix.Kind == dialect.SearchVector {
		kind = "vector"
	}
	return fmt.Sprintf("%s %v", kind, ix.Fields)
}

// validateSearchIndex checks an index and fills its default sidecar name. table
// is the model's table; valid is the set of the model's Go field names.
func validateSearchIndex(ix *SearchIndex, table string, valid map[string]bool) error {
	if len(ix.Fields) == 0 {
		return fmt.Errorf("orm: search index on %q declares no fields", table)
	}
	for _, f := range ix.Fields {
		if !valid[f] {
			return fmt.Errorf("orm: search index on %q references unknown field %q", table, f)
		}
	}
	switch ix.Kind {
	case dialect.SearchVector:
		if len(ix.Fields) != 1 {
			return fmt.Errorf("orm: vector index on %q must cover exactly one field, got %d", table, len(ix.Fields))
		}
		if ix.Dim <= 0 {
			return fmt.Errorf("orm: vector index on %q.%s needs a positive dim", table, ix.Fields[0])
		}
		if ix.Name == "" {
			ix.Name = table + "_vec"
		}
	case dialect.SearchFullText:
		if ix.Sync == SyncHooks {
			noun := "field"
			if len(ix.Fields) > 1 {
				noun = "fields"
			}
			return fmt.Errorf("orm: full-text index on %q %s %s: hook sync is not supported — a full-text index is kept in sync by triggers", table, noun, strings.Join(ix.Fields, ", "))
		}
		if len(ix.Weights) != 0 && len(ix.Weights) != len(ix.Fields) {
			return fmt.Errorf("orm: full-text index on %q has %d weights for %d fields", table, len(ix.Weights), len(ix.Fields))
		}
		if ix.Name == "" {
			ix.Name = table + "_fts"
		}
	default:
		return fmt.Errorf("orm: search index on %q has unknown kind %v", table, ix.Kind)
	}
	switch ix.Sync {
	case SyncAuto, SyncTriggers, SyncHooks:
	default:
		return fmt.Errorf("orm: search index on %q has unknown sync mode %v", table, ix.Sync)
	}
	return validateSearchOptions(*ix, table)
}

// structFieldNames returns the set of exported, non-relation Go field names of t,
// recursing through embedded structs (matching how columns are walked).
func structFieldNames(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for sf := range t.Fields() {
			if !sf.IsExported() {
				continue
			}
			if _, emb := scan.EmbeddedInfo(sf); emb {
				et := sf.Type
				for et.Kind() == reflect.Pointer {
					et = et.Elem()
				}
				if et.Kind() == reflect.Struct {
					walk(et)
				}
				continue
			}
			out[sf.Name] = true
		}
	}
	walk(t)
	return out
}

// searchIndexesFromTags walks a struct's fields and builds one SearchIndex per
// field tagged with a `vector` or `fts` marker. Tags express the common
// single-field case; combined multi-field indexes use the SearchIndexes method.
// table is the model's table, named by an error for an unknown option value.
func searchIndexesFromTags(t reflect.Type, table string) ([]SearchIndex, error) {
	var out []SearchIndex
	hidden := scan.ShadowedIn(t)
	var walk func(reflect.Type, []int) error
	walk = func(t reflect.Type, index []int) error {
		for i := range t.NumField() {
			sf := t.Field(i)
			at := append(slices.Clone(index), i)
			if !sf.IsExported() || hidden.Has(at) {
				continue
			}
			if _, emb := scan.EmbeddedInfo(sf); emb {
				et := sf.Type
				for et.Kind() == reflect.Pointer {
					et = et.Elem()
				}
				if et.Kind() == reflect.Struct {
					if err := walk(et, at); err != nil {
						return err
					}
				}
				continue
			}
			ix, ok, err := searchTagOf(sf, table)
			if err != nil {
				return err
			}
			if ok {
				out = append(out, ix)
			}
		}
		return nil
	}
	if err := walk(t, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// searchTagOf reads a dedicated `vec:` or `fts:` (alias `fts5:`) struct tag whose
// value is a ;-separated list of key=value options (see vecTagKeys and
// ftsTagKeys; any other key is an error). ok is false when the field carries no
// search tag. A combined multi-column index uses the SearchIndexes method
// instead. Option values are parsed into their typed form here, once.
func searchTagOf(sf reflect.StructField, table string) (SearchIndex, bool, error) {
	vecTag, hasVec := tagVec.lookup(sf)
	ftsTag, hasFTS := tagFTS.lookup(sf)
	if !hasFTS {
		ftsTag, hasFTS = tagFTS5.lookup(sf)
	}
	switch {
	case hasVec && hasFTS:
		return SearchIndex{}, false, fmt.Errorf("orm: field %q is tagged both vec and fts", sf.Name)
	case hasVec:
		return parseVecTag(sf.Name, vecTag, table)
	case hasFTS:
		return parseFTSTag(sf.Name, ftsTag, table)
	}
	return SearchIndex{}, false, nil
}

// vecTagKeys and ftsTagKeys are the keys a vec: and an fts: tag accept.
var (
	vecTagKeys = []featureTagKey{vecDim, vecMetric, vecEncoding, searchTable, searchSync}
	ftsTagKeys = []featureTagKey{ftsTokenize, ftsDetail, ftsPrefix, ftsWeights, searchTable, searchSync, ftsExternal, ftsContentless}
)

func parseVecTag(field, tag, table string) (SearchIndex, bool, error) {
	opts, err := parseSubOpts(field, tagVec, tag, vecTagKeys)
	if err != nil {
		return SearchIndex{}, false, err
	}
	dim, err := strconv.Atoi(strings.TrimSpace(opts[vecDim]))
	if err != nil {
		return SearchIndex{}, false, fmt.Errorf("orm: field %q vec tag needs dim=N, got %q", field, opts[vecDim])
	}
	ix := VectorIndex(field, dim)
	if m, ok := opts[vecMetric]; ok {
		if ix.Metric, err = parseMetric(m); err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: field %q: %w", field, err)
		}
	}
	if e := opts[vecEncoding]; e != "" {
		if ix.Encoding, err = dialect.ParseVectorEncoding(e); err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: vector index on %q: %w", table, err)
		}
	}
	if err := applyCommonSearchOpts(&ix, opts); err != nil {
		return SearchIndex{}, false, fmt.Errorf("orm: field %q: %w", field, err)
	}
	return ix, true, nil
}

func parseFTSTag(field, tag, table string) (SearchIndex, bool, error) {
	opts, err := parseSubOpts(field, tagFTS, tag, ftsTagKeys)
	if err != nil {
		return SearchIndex{}, false, err
	}
	ix := FullTextIndex(field)
	// external=false selects in-table content and contentless=true contentless
	// content; validateSearchIndex accepts only external content.
	for _, m := range []struct {
		key  featureTagKey
		when bool
		mode FTSContent
	}{{ftsExternal, false, FTSContentInTable}, {ftsContentless, true, FTSContentless}} {
		v, ok := opts[m.key]
		if !ok {
			continue
		}
		on, err := scan.ParseFlag(v, true)
		if err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: field %q fts tag %s=%q: %w", field, m.key, v, err)
		}
		if on == m.when {
			ix.Content = m.mode
		}
	}
	if tk := opts[ftsTokenize]; tk != "" {
		ix.Tokenizer = strings.ReplaceAll(tk, "+", " ") // gosqlite "porter+unicode61" -> "porter unicode61"
	}
	if d := opts[ftsDetail]; d != "" {
		if ix.Detail, err = dialect.ParseFTSDetail(d); err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: full-text index on %q: %w", table, err)
		}
	}
	if p := opts[ftsPrefix]; p != "" {
		lengths, err := parseIntList(p)
		if err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: field %q prefix: %w", field, err)
		}
		ix.Prefix = lengths
	}
	if w := opts[ftsWeights]; w != "" {
		ws, err := parseFloatList(w)
		if err != nil {
			return SearchIndex{}, false, fmt.Errorf("orm: field %q weights: %w", field, err)
		}
		ix.Weights = ws
	}
	if err := applyCommonSearchOpts(&ix, opts); err != nil {
		return SearchIndex{}, false, fmt.Errorf("orm: field %q: %w", field, err)
	}
	return ix, true, nil
}

// parseSubOpts parses a ;-separated list of key=value (or bare-key) options into
// a map by key, matched in any letter case. A key not in allowed is an error
// naming field and the key; kind (tagVec or tagFTS) names the tag in the
// message.
func parseSubOpts(field string, kind featureTag, s string, allowed []featureTagKey) (map[featureTagKey]string, error) {
	out := map[featureTagKey]string{}
	for part := range strings.SplitSeq(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		key := featureTagKey(strings.ToLower(strings.TrimSpace(k)))
		if !slices.Contains(allowed, key) {
			want := make([]string, len(allowed))
			for i, a := range allowed {
				want[i] = string(a)
			}
			return nil, fmt.Errorf("orm: field %q: unknown %s tag key %q (want one of %s)", field, kind, key, strings.Join(want, ", "))
		}
		out[key] = strings.TrimSpace(v)
	}
	return out, nil
}

func parseFloatList(s string) ([]float64, error) {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	out := make([]float64, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", f)
		}
		out = append(out, n)
	}
	return out, nil
}

// applyCommonSearchOpts reads option keys shared by both index kinds (table name
// and sync mode).
func applyCommonSearchOpts(ix *SearchIndex, opts map[featureTagKey]string) error {
	if name := opts[searchTable]; name != "" {
		ix.Name = name
	}
	if s, ok := opts[searchSync]; ok {
		m, err := parseSyncMode(s)
		if err != nil {
			return err
		}
		ix.Sync = m
	}
	return nil
}

// parseIntList parses a list of ints separated by spaces or commas (so a prefix
// list reads the same under the comma-delimited orm tag and the
// semicolon-delimited gorm tag).
func parseIntList(s string) ([]int, error) {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
	out := make([]int, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", f)
		}
		out = append(out, n)
	}
	return out, nil
}
