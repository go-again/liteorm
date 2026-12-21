package lob

import (
	"testing"

	"gosqlite.org/blobstore"
	"liteorm.org/orm"
)

// Every orm level maps to the engine level and back, and to the wire token the
// remote provision op takes ("" for none); a value outside the set is stored raw.
func TestCompressionTables(t *testing.T) {
	cases := []struct {
		level  orm.Compression
		engine blobstore.Compression
		wire   string
	}{
		{orm.CompressionNone, blobstore.CompressionNone, ""},
		{orm.CompressionFastest, blobstore.CompressionFastest, "fastest"},
		{orm.CompressionFast, blobstore.CompressionFast, "fast"},
		{orm.CompressionDefault, blobstore.CompressionDefault, "default"},
		{orm.CompressionBetter, blobstore.CompressionBetter, "better"},
		{orm.CompressionBest, blobstore.CompressionBest, "best"},
		{orm.Compression(9), blobstore.CompressionNone, ""},
		{orm.Compression(-1), blobstore.CompressionNone, ""},
	}
	for _, c := range cases {
		if got := toBlobstoreCompression(c.level); got != c.engine {
			t.Errorf("toBlobstoreCompression(%v) = %v, want %v", c.level, got, c.engine)
		}
		if got := compressName(c.level); got != c.wire {
			t.Errorf("compressName(%v) = %q, want %q", c.level, got, c.wire)
		}
		if c.level < 0 || c.level > orm.CompressionBest {
			continue
		}
		if got := fromBlobstoreCompression(c.engine); got != c.level {
			t.Errorf("fromBlobstoreCompression(%v) = %v, want %v", c.engine, got, c.level)
		}
	}
}
