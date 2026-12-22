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
