---
name: large-objects
description: Use when storing large or growing binary content (files, uploads, blobs) in SQLite as streamed io.ReaderAt/io.WriterAt instead of loading whole []byte — the orm.LOB field + liteorm.org/dialect/sqlite/lob.
---

# Large objects (streamed content)

Import `liteorm.org/dialect/sqlite/lob`. A large object is binary content too big to load whole — a file, an upload, a media blob — stored in SQLite and read/written incrementally at O(chunk) memory, never materialized as a `[]byte`. SQLite-only and capability-gated: the helpers take the `*liteorm.DB` opened by `liteorm.org/dialect/sqlite` and return `sqlite.ErrUnsupportedSession` for any other dialect and for a transaction handle (use `lob.InTx` for transactional content). The streaming engine is the sibling driver's `gosqlite.org/blobstore`; this package is the typed, model-bound front door over it.

The row stores only an 8-byte object **id** (an INTEGER column); the bytes live in a content sidecar and are addressed out-of-band. Importing the package registers the `AutoMigrate` provisioner, so a LOB field provisions its content store the same way a search index provisions its sidecar.

## Declare the field

```go
type File struct {
	ID      int64   `orm:"id,pk"`
	Path    string  `orm:"path,unique"`
	Content orm.LOB `lob:"chunk=1m;compress=better"` // both optional
}

orm.AutoMigrate[File](ctx, db) // creates `files` + the `files_content` object store
```

- `orm.LOB` is an INTEGER column holding the content object's id. It loads with the row (8 bytes); the **bytes never do**. A zero LOB is unallocated — the object is created on the first write and its id is written back into the struct and the row.
- `lob:"chunk=<size>"` tunes the per-object chunk size (k/m/g suffix, 1024-based; positive and at most `1g`; default ~64 KiB, frozen per object at creation). Larger chunks suit big streamed files; smaller chunks waste less tail space for many small objects.
- `lob:"compress=<level>"` stores content compressed (`fastest|fast|default|better|best`; a bare `compress` means `default`; `compress=none` stores it uncompressed, as omitting the option does). In Go these are the `orm.Compression` constants; `String()` returns the tag token. An unknown `lob` option is an error. The mode is frozen per object at creation and reads are mode-agnostic, so raw and compressed objects coexist in one store. It fits write-once / streamed compressible content (files, logs, JSON); skip it for already-compressed payloads or hot random partial updates (a partial write of a compressed object read-modify-writes its whole chunk). **Prefer a larger `chunk` when compressing**, and it composes with at-rest encryption (content is compressed before the pages are encrypted).
- Needs a single-column primary key (the object id is keyed back to the row by PK).
- **Per-database override (operator flags):** the tag is the default; override per field on AutoMigrate with `orm.WithLOBChunkSize("Content", n)` / `orm.WithLOBCompression("Content", orm.CompressionBest)` (each overrides only its knob; an unknown field name, a chunk outside 1 byte–1 GiB, or a bad compression level errors). Since chunk/compression are frozen per object at creation, an override is a default for *new* objects, not persisted — pass the flag consistently every launch, and AutoMigrate before the first `lob.OpenWriter`. The options are fixed at the store's first open per database for the process; a later AutoMigrate with different options is a no-op. Introspect via the `LOBFields` of the schema that `orm.SchemaOf[T]()` returns (never mutate it).

## Stream content

```go
f := &File{Path: "/video.mp4"}
repo.Create(ctx, f)                         // Content unallocated until first write

w, _ := lob.OpenWriter(ctx, db, f, "Content")     // io.WriterAt + io.Closer; allocates on first use
io.Copy(io.NewOffsetWriter(w, 0), src)      // or w.WriteAt(p, off) at arbitrary offsets
w.Close()                                   // f.Content is now Allocated()

r, _ := lob.OpenReader(ctx, db, f, "Content")     // io.ReaderAt + io.Closer
chunk, _ := io.ReadAll(io.NewSectionReader(r, 1<<20, 4096)) // read a 4 KiB range at 1 MiB
r.Close()

n, _  := lob.Size(ctx, db, f, "Content")    // logical length in bytes (0 if never written)
lob.Truncate(ctx, db, f, "Content", 0)      // grow (sparse) or shrink
lob.Drop(ctx, db, f, "Content")             // free the content; resets the field to unallocated
```

- `WriteAt` offsets may be written in any order; gaps are sparse (read back as zeros). Each `WriteAt` is durable on return.
- `OpenReader` of a field never written returns `lob.ErrNotAllocated` (treat as empty). `Size` of it returns `0`.

## More operations

- **Per-object compression:** `lob.OpenWriter(ctx, db, f, "Content", lob.WithCompression(orm.CompressionBest))` sets one object's level (overrides the tag; raw + compressed coexist). `lob.SetCompression(ctx, db, f, "Content", c)` changes/converts an existing object (content preserved).
- **`lob.Stat(ctx, db, f, "Content")`** → `lob.Info{Size, StoredBytes, UniqueBytes, SharedBytes, Ratio, ChunkSize, Compressed, Level}`. `Level` is the level set on this object with `WithCompression` or `SetCompression`; it is `orm.CompressionNone` when the level comes from the field's tag, so test `Compressed` to know whether the content is compressed.
- **`lob.Clone(ctx, db, dst, src, "Content")`** — O(metadata) copy-on-write copy of a large object.
- **`n, err := lob.WriteFrom(ctx, db, row, "Content", r)`** — stream an `io.Reader` into the object (one txn); a failed first write, a canceled one included, frees the object and leaves the field unallocated (local and remote). `lob.WriteFromTx(ctx, tx, row, "Content", r) (int64, error)` is the in-transaction variant.
- **Versioning:** `lob.NewVersion(…, lob.WithLabel("v1"))`, `lob.ListVersions`, `lob.OpenVersion(…, n)`, `lob.SetRetention(…, lob.RetentionPolicy{KeepVersions: N})` / `lob.Prune`; default retention at allocate via `lob.WithRetention(lob.RetentionPolicy{…})`.
- **Remote (quicSQL):** only `WriteFrom`/`ReadAll`/`Size`/`Drop` work over the wire; objects take the field's `lob` tag defaults, and a remote `WriteFrom` with `WithCompression`/`WithRetention` returns `sqlite.ErrUnsupportedSession`.
- **Dedup:** tag `lob:"dedup"` (or `orm.WithLOBDedup`) → content-addressed block dedup for the store (store-wide, fixed at first open).
- **Atomic row+content:** `lob.InTx(ctx, db, func(tx *lob.Tx) error { … })` runs ORM writes via `tx.Session()` and content via `lob.OpenWriterTx`/`lob.WriteFromTx`/`lob.DropTx` on one transaction (begun with `BEGIN IMMEDIATE`) — they commit/roll back together, and a canceled `ctx` still rolls back (a connection whose rollback fails is discarded, never reused). A rollback restores each row's object-id field to its pre-transaction value, so retrying with the same struct is safe; after an error from `COMMIT` itself, re-read the row first. AutoMigrate first; pool > 1 conn (default).

## Lifecycle & pitfalls

- **Content writes are not in the ORM transaction by default.** A plain `lob.OpenWriter` write commits on its own pooled connection; use `lob.InTx` (above) when the row and content must be atomic. Default pattern otherwise: **stream bytes, then commit metadata**.
- **Free content on hard-delete.** Deleting the row does not delete its content. Call `lob.Drop` when you hard-delete — typically from a `BeforeDelete` hook on the model. Soft-delete keeps the content (so `Restore` still has it); only hard-delete should `Drop`.
- **Allocation is leak-tolerant.** The id is allocated on first write and persisted by a follow-up update; a crash in that window leaves an orphaned content object (wasted space, never corruption). `OpenWriter` best-effort-frees the object if the persist fails.
- **Import is required.** A model with a LOB field that is migrated without importing `liteorm.org/dialect/sqlite/lob` fails `AutoMigrate` loudly (it names the missing import) rather than silently skipping the content store.
- A helper on a non-`dialect/sqlite` session returns `sqlite.ErrUnsupportedSession`.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/sqlite/lob and https://pkg.go.dev/liteorm.org/orm#LOB
