package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
)

// LOB is a large-object column: an INTEGER column that holds a content object's
// id, not the bytes. The row carries only the id (8 bytes); the content itself is
// streamed out-of-band through liteorm.org/dialect/sqlite/lob (Open/Read), never
// materialized with the row — so a multi-GB value never loads into memory. A zero
// LOB is unallocated; the backing object is created on the first write.
//
// Declare it as a field type. AutoMigrate provisions the backing object store (a
// SQLite-only sidecar) when liteorm.org/dialect/sqlite/lob is imported. Tune it
// with a `lob:"..."` tag (semicolon-separated): `chunk=<size>` sets the per-object
// chunk size (e.g. chunk=1m, with a k/m/g suffix) and `compress=<level>` stores
// content compressed (see [Compression]). Both are frozen per object at creation;
// omitted, the backend defaults apply.
type LOB int64

// Allocated reports whether a content object has been created for this field yet
// (a nonzero id). A freshly Created row's LOB is unallocated until first written.
func (l LOB) Allocated() bool { return l != 0 }

// ID returns the underlying object id (0 when unallocated). It is for the
// dialect/sqlite/lob streaming helpers; application code addresses content
// through those, not by the raw id.
func (l LOB) ID() int64 { return int64(l) }

var lobType = reflect.TypeFor[LOB]()

// Compression selects whether (and how hard) a large-object store compresses the
// content it writes. Levels run from fastest (least reduction) to best (most); the
// backend codec is abstracted away. The mode is frozen per object at allocation,
// and reads are mode-agnostic — raw and compressed objects coexist in one store.
//
// It is a per-store setting for large-object content only. The vault package's
// Compression (liteorm.org/dialect/sqlite/vault) is a different setting with
// the same level names: it compresses the pages of a whole database file at
// rest, and the two are set and typed independently.
//
// Compression trades CPU and memory for storage: a compressed object cannot use
// in-place incremental I/O, so a partial write read-modify-writes its whole chunk.
// It suits write-once / read-mostly or streamed compressible content (files, logs,
// JSON), not hot random partial updates or already-compressed payloads. Prefer a
// larger chunk size when compressing.
type Compression int

const (
	CompressionNone    Compression = iota // store raw (default)
	CompressionFastest                    // lowest latency, least reduction
	CompressionFast                       // low latency, more reduction than CompressionFastest
	CompressionDefault                    // balanced — the recommended setting when compressing
	CompressionBetter                     // more reduction than CompressionDefault, slower
	CompressionBest                       // most reduction, slowest
)

// compressionNames are the levels' tag tokens, indexed by level.
var compressionNames = []string{"none", "fastest", "fast", "default", "better", "best"}

// String returns the level's tag token: "none", "fastest", "fast", "default",
// "better" or "best"; a value outside the set renders as "Compression(n)".
func (c Compression) String() string {
	if c >= 0 && int(c) < len(compressionNames) {
		return compressionNames[c]
	}
	return "Compression(" + strconv.Itoa(int(c)) + ")"
}

// LOBField is a declared large-object column on a model: the base-table column
// holding the object id, plus its provisioning options.
type LOBField struct {
	GoName      string      // the Go field name
	Column      string      // the base-table column holding the object id
	Index       []int       // the field's index path in the model struct
	ChunkSize   int         // 0 = backend default
	Compression Compression // CompressionNone = store raw (default)
	Dedup       bool        // content-addressed block deduplication for the store
}

// LOBProvisionOptions are the backend-neutral options for provisioning one LOB
// store, passed to the registered provisioner.
type LOBProvisionOptions struct {
	ChunkSize   int         // the chunk size in bytes; 0 = backend default
	Compression Compression // the store's compression level
	Dedup       bool        // content-addressed block deduplication
}

// lobProvisioner is installed by a backend that can provision object stores
// (liteorm.org/dialect/sqlite/lob, from its init). It is nil on a build that
// never imports such a backend — then a model with a LOB field fails AutoMigrate
// loudly rather than silently skipping the sidecar.
var lobProvisioner func(ctx context.Context, sess liteorm.Session, store string, opts LOBProvisionOptions) error

// RegisterLOBProvisioner installs the object-store provisioner. It is called from
// the init of liteorm.org/dialect/sqlite/lob; applications never call it directly.
func RegisterLOBProvisioner(fn func(ctx context.Context, sess liteorm.Session, store string, opts LOBProvisionOptions) error) {
	lobProvisioner = fn
}

// LOBStoreName is the object-store name for a model's LOB column, "<table>_<column>".
// The dialect/sqlite/lob helpers derive the same name, so a model field maps to a
// stable store across processes.
func LOBStoreName(table, column string) string { return table + "_" + column }

// provisionLOBs creates the backing object store for each declared LOB field,
// idempotently, via the registered provisioner. A model with a LOB field but no
// provisioner registered is a loud error (the dialect/sqlite/lob import is missing).
func provisionLOBs(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) error {
	// Reject a WithLOB* override naming a non-LOB field (a typo) up front, before
	// any store is provisioned — fail-fast rather than after DDL side effects.
	known := make(map[string]bool, len(s.LOBFields))
	for _, lf := range s.LOBFields {
		known[lf.GoName] = true
	}
	if err := unknownLOBOverride(cfg, known, s.Table); err != nil {
		return err
	}
	if len(s.LOBFields) == 0 {
		return nil
	}
	if lobProvisioner == nil {
		return fmt.Errorf("orm: model %q has a LOB field but no large-object provisioner is registered — import liteorm.org/dialect/sqlite/lob", s.Table)
	}
	for _, lf := range s.LOBFields {
		// Tag is the default; AutoMigrate's WithLOB* options override per field.
		opts := LOBProvisionOptions{ChunkSize: lf.ChunkSize, Compression: lf.Compression, Dedup: lf.Dedup}
		for _, mut := range cfg.lobOverrides[lf.GoName] {
			mut(&opts)
		}
		if err := lobProvisioner(ctx, sess, LOBStoreName(s.Table, lf.Column), opts); err != nil {
			return fmt.Errorf("orm: provision LOB %q.%q: %w", s.Table, lf.Column, err)
		}
	}
	return nil
}

// unknownLOBOverride reports the first WithLOB* override that names a field which
// is not an orm.LOB field on the model, so a misspelled field name fails loudly
// instead of silently doing nothing.
func unknownLOBOverride(cfg migrateConfig, known map[string]bool, table string) error {
	for field := range cfg.lobOverrides {
		if !known[field] {
			return fmt.Errorf("orm: WithLOB* override names %q, which is not an orm.LOB field on %q", field, table)
		}
	}
	return nil
}

// resolveLOBFields collects the model's LOB columns (fields of type orm.LOB) and
// their tag options. It runs after the columns are built, reading each field's
// resolved column name from the schema.
func resolveLOBFields(t reflect.Type, s *Schema) error {
	for _, f := range s.Fields {
		sf := t.FieldByIndex(f.Index)
		if sf.Type != lobType {
			continue
		}
		lf, err := lobOptions(sf)
		if err != nil {
			return err
		}
		lf.Column, lf.Index = f.Column, f.Index
		s.LOBFields = append(s.LOBFields, lf)
	}
	return nil
}

// lobOptions parses a field's `lob:"chunk=...;..."` tag. A missing tag yields zero
// options (backend defaults).
func lobOptions(sf reflect.StructField) (LOBField, error) {
	lf := LOBField{GoName: sf.Name}
	tag, ok := tagLOB.lookup(sf)
	if !ok {
		return lf, nil
	}
	for opt := range strings.SplitSeq(tag, ";") {
		opt = strings.TrimSpace(opt)
		if opt == "" {
			continue
		}
		k, v, hasVal := strings.Cut(opt, "=")
		switch featureTagKey(strings.ToLower(strings.TrimSpace(k))) {
		case lobChunk:
			n, err := parseByteSize(strings.TrimSpace(v))
			if err != nil {
				return lf, fmt.Errorf("orm: LOB field %q: bad chunk size %q: %w", sf.Name, v, err)
			}
			lf.ChunkSize = n
		case lobCompress:
			c, err := parseCompression(strings.TrimSpace(v), hasVal)
			if err != nil {
				return lf, fmt.Errorf("orm: LOB field %q: bad compress level %q: %w", sf.Name, v, err)
			}
			lf.Compression = c
		case lobDedup:
			b, err := scan.ParseFlag(strings.TrimSpace(v), hasVal)
			if err != nil {
				return lf, fmt.Errorf("orm: LOB field %q: bad dedup value %q: %w", sf.Name, v, err)
			}
			lf.Dedup = b
		default:
			return lf, fmt.Errorf("orm: LOB field %q: unknown lob option %q", sf.Name, k)
		}
	}
	return lf, nil
}

// maxLOBChunkSize is the largest chunk size a large-object store accepts
// (1 GiB): a chunk is held whole in memory while it is read or written.
const maxLOBChunkSize = 1 << 30

// parseByteSize parses a chunk size: a positive byte count with an optional
// k/m/g (1024-based) suffix, at most maxLOBChunkSize.
func parseByteSize(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	mult := 1
	switch s[len(s)-1] {
	case 'k', 'K':
		mult, s = 1<<10, s[:len(s)-1]
	case 'm', 'M':
		mult, s = 1<<20, s[:len(s)-1]
	case 'g', 'G':
		mult, s = 1<<30, s[:len(s)-1]
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("must be positive")
	}
	if n > maxLOBChunkSize/mult { // also keeps n*mult from overflowing
		return 0, fmt.Errorf("must be at most 1g (%d bytes)", maxLOBChunkSize)
	}
	return n * mult, nil
}

// parseCompression maps a `compress` tag value to a Compression level. A bare
// `compress` (or `compress=`) means the balanced default; a named level picks it
// explicitly. hasVal distinguishes `compress` (no '=') from `compress=`. The
// accepted grammar matches the documented levels exactly — no boolean aliases.
func parseCompression(v string, hasVal bool) (Compression, error) {
	if !hasVal {
		return CompressionDefault, nil
	}
	v = strings.ToLower(v)
	if v == "" {
		return CompressionDefault, nil
	}
	if i := slices.Index(compressionNames, v); i >= 0 {
		return Compression(i), nil
	}
	return CompressionNone, fmt.Errorf("want %s", strings.Join(compressionNames, "|"))
}
