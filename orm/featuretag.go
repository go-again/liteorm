package orm

import "reflect"

// featureTag is a struct tag that configures a column feature: a large object
// or a search index. Its value is a ;-separated list of key=value options, a
// grammar of its own, unlike the db, orm and gorm tags (scan.TagKind) that
// name a column and share the tag option keys.
type featureTag string

const (
	tagLOB  featureTag = "lob"  // a large-object column's options (see lobOptions)
	tagVec  featureTag = "vec"  // a vector index (see parseVecTag)
	tagFTS  featureTag = "fts"  // a full-text index (see parseFTSTag)
	tagFTS5 featureTag = "fts5" // a gosqlite-compatible alias of fts
)

// lookup returns the content of sf's tag of this kind, and whether sf has one.
func (t featureTag) lookup(sf reflect.StructField) (string, bool) {
	return sf.Tag.Lookup(string(t))
}

// featureTagKey is the key of an option in a feature tag's value, matched in
// any letter case. One type serves the three tags, since they share one
// grammar and the vec and fts tags share the table and sync keys; each tag's
// parser accepts only its own keys.
type featureTagKey string

const (
	lobChunk    featureTagKey = "chunk"    // lob: the chunk size (see parseByteSize)
	lobCompress featureTagKey = "compress" // lob: the compression level
	lobDedup    featureTagKey = "dedup"    // lob: content deduplication, a flag

	vecDim      featureTagKey = "dim"      // vec: the vector's dimension
	vecMetric   featureTagKey = "metric"   // vec: the distance metric
	vecEncoding featureTagKey = "encoding" // vec: the stored element encoding

	ftsTokenize    featureTagKey = "tokenize"    // fts: the tokenizer
	ftsDetail      featureTagKey = "detail"      // fts: the FTS5 detail level
	ftsPrefix      featureTagKey = "prefix"      // fts: prefix-index lengths
	ftsWeights     featureTagKey = "weights"     // fts: per-column rank weights
	ftsExternal    featureTagKey = "external"    // fts: external content, a flag
	ftsContentless featureTagKey = "contentless" // fts: contentless, a flag

	searchTable featureTagKey = "table" // vec and fts: the index table's name
	searchSync  featureTagKey = "sync"  // vec and fts: the sync mode
)
