# Large objects

The `liteorm.org/dialect/sqlite/lob` package gives a model a field whose value is *streamed* content rather than a materialized `[]byte`: a file, an upload, a media blob — anything too large to load whole. It is SQLite-only and capability-gated: every helper takes the `*liteorm.DB` opened by `liteorm.org/dialect/sqlite` and returns `sqlite.ErrUnsupportedSession` for any other dialect, and for a transaction handle, since content I/O runs on its own pooled connection. Over a remote quicSQL session only whole-object transfer works; see [Remote feature scope](quicsql.md#remote-feature-scope). To write content inside a transaction, use `lob.InTx` (see [Transactions](#transactions)). The streaming engine is the sibling driver's `gosqlite.org/blobstore` (a chunked, growable object store with O(chunk) memory and correct incremental BLOB I/O); this package is the typed, model-bound front door over it.

An ORM normally maps a BLOB column to a `[]byte` struct field, loaded and stored whole — exactly what you must *not* do for a multi-gigabyte upload. A large object is different: the model row stores only an 8-byte object **id** (an INTEGER column), and the bytes live in a content sidecar addressed out-of-band. It is the same *sidecar* shape LiteORM already uses for search — your table owns the row, a content store owns the bytes, and the row's id ties them together — so `AutoMigrate` provisions it the same way it provisions a full-text or vector index.

## Declare the field

Give the model a field of type `orm.LOB`. Importing the `lob` package registers the provisioner, so `AutoMigrate` creates the backing object store automatically.

```go
import (
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

type File struct {
	ID      int64   `orm:"id,pk"`
	Path    string  `orm:"path,unique"`
	Content orm.LOB `lob:"chunk=1m"` // optional per-object chunk size (k/m/g suffix)
}

orm.AutoMigrate[File](ctx, db) // creates `files` and provisions the `files_content` object store
```

`orm.LOB` is an INTEGER column holding the content object's id. It loads with the row — eight bytes — but the **content never does**. A zero `LOB` is unallocated: the object is created on the first write, and its id is written back both into the struct and into the row. The `lob:"chunk=<size>"` tag tunes the per-object chunk size (frozen per object at creation); the size is a positive byte count with an optional `k`/`m`/`g` (1024-based) suffix, at most `1g`, since a chunk is held whole in memory while it is read or written. Omit it for the default. An unknown `lob` option is an error. A model with a large object needs a single-column primary key, which keys the object back to its row.

## Compression

Add `compress=<level>` to the `lob` tag to store content compressed at rest — `lob:"chunk=1m;compress=better"`. The levels run `fastest`, `fast`, `default`, `better`, `best` (a bare `compress` means `default`), and `compress=none` stores the content uncompressed, the same as omitting the option; the underlying compression algorithm is abstracted away. In Go the levels are the `orm.Compression` constants, whose `String` method returns the tag token (`orm.CompressionBetter.String()` is `"better"`), so a level read from a flag or logged at startup uses the tag's spelling. Like the chunk size, the mode is frozen per object when it is created, and reads are mode-agnostic — so raw and compressed objects coexist in one store, and turning compression on for a model never breaks the objects already written under it.

Compression trades CPU and memory for storage, and it changes the I/O profile: a compressed object cannot use in-place incremental BLOB I/O, so a read decompresses a whole chunk and a partial write read-modify-writes one (a write that covers a full chunk skips the read). That makes it a good fit for write-once or sequentially-streamed compressible content — files, logs, JSON — and a poor one for already-compressed payloads or hot random partial updates. Prefer a larger chunk size when compressing, and note that compression composes with [at-rest encryption](encryption.md): content is compressed first, then the pages are encrypted.

## Per-database overrides (operator flags)

The tag is a compile-time default. To let an operator choose chunk size and compression *per database* — wired to a CLI flag, say — override them on `AutoMigrate`, by Go field name:

```go
orm.AutoMigrate[File](ctx, db,
	orm.WithLOBChunkSize("Content", chunk),
	orm.WithLOBCompression("Content", comp),
)
```

Each option overrides only its own knob (the tag still supplies the other); an override naming a field that is not an `orm.LOB` field, a chunk size outside 1 byte to 1 GiB, or an unknown compression level fails `AutoMigrate` loudly. Because chunk size and compression are frozen per object at creation, an override is a **default for newly created objects, not a persisted property of the database**: pass the flag consistently across launches (older objects keep the level they were written with, and reads are mode-agnostic), and run `AutoMigrate` before the first `lob.OpenWriter` so the store is provisioned with the chosen options before anything allocates. The resolved options are fixed at the store's **first open per database for the process lifetime** — a later `AutoMigrate` with different options is a no-op for a store already opened — so settle the flags once at startup. For read-only introspection — to log the resolved settings at startup — read the `LOBFields` of the schema that `orm.SchemaOf[File]()` returns (do not mutate it).

## Stream content

```go
f := &File{Path: "/reports/q3.csv"}
repo.Create(ctx, f) // Content is unallocated until the first write

w, _ := lob.OpenWriter(ctx, db, f, "Content")  // io.WriterAt + io.Closer
io.Copy(io.NewOffsetWriter(w, 0), src)   // src is any io.Reader — nothing is buffered whole
w.Close()                                // f.Content is now Allocated()

r, _ := lob.OpenReader(ctx, db, f, "Content")  // io.ReaderAt + io.Closer
mid, _ := io.ReadAll(io.NewSectionReader(r, 1<<20, 4096)) // a 4 KiB range at 1 MiB
r.Close()

size, _ := lob.Size(ctx, db, f, "Content")  // logical length (0 if never written)
lob.Truncate(ctx, db, f, "Content", 0)      // grow (sparse) or shrink
lob.Drop(ctx, db, f, "Content")             // free the content; field resets to unallocated
```

`WriteAt` offsets may be written in any order, and gaps are sparse — they read back as zeros — so a chunked upload that arrives out of order needs no reassembly buffer. `Read` of a field that was never written returns `lob.ErrNotAllocated` (treat it as empty content); `Size` of it returns zero.

## More operations

- **Per-object compression.** Pass `lob.WithCompression(orm.CompressionBest)` to `OpenWriter` (or `Truncate`) to set the at-rest compression of the object it allocates, overriding the field's tag default for that object only — raw and compressed objects coexist in one store. Over a remote [quicSQL](quicsql.md#remote-feature-scope) session, objects take the field's tag default and a per-call `WithCompression` is rejected with `sqlite.ErrUnsupportedSession`. Change an existing object's level, or convert it raw↔compressed with content preserved, via `lob.SetCompression(ctx, db, &row, "Content", orm.CompressionBest)`.
- **Stat.** `lob.Stat(ctx, db, &row, "Content")` returns a `lob.Info`: logical `Size`, on-disk `StoredBytes`, whether the content is `Compressed` and at what `Ratio`, the object's `ChunkSize`, and the `UniqueBytes` / `SharedBytes` split that shows how much a clone shares. `Level` is the level set on this object, by `WithCompression` or `SetCompression`, and `CompressionNone` when none was: a level that comes from the field's tag is not reported there.
- **Clone.** `lob.Clone(ctx, db, &dst, &src, "Content")` makes `dst`'s content a copy-on-write copy of `src`'s — O(metadata), no bytes copied; the two share storage until one is written. A cheap "duplicate this asset."
- **Write from a reader.** `lob.WriteFrom(ctx, db, &row, "Content", r)` streams an `io.Reader` straight into the object in one engine transaction (allocating on first use) — the "save this upload" one-liner. If the first write to a field fails (the reader errors, say), the object it allocated is freed and the field stays unallocated, locally and over a remote session alike, even when the write failed because its context was canceled; a failed later write keeps the object. If freeing the object fails as well, `WriteFrom` returns both errors and the field keeps the empty object, which the next write uses. `lob.WriteFromTx` is its in-transaction variant.
- **Read whole.** `lob.ReadAll(ctx, db, &row, "Content")` returns the entire content as a `[]byte` — the whole-object counterpart of `OpenReader`, for content you know is small enough to hold. A never-written field returns `lob.ErrNotAllocated`.
- **Enumerate a store.** `lob.List[File](ctx, db, "Content")` returns every live object in the store behind a field as `lob.Object{ID, CreatedAt, Size}`, in ascending id order. It reads the store, not the table, so it also surfaces objects no row points at anymore — the input to an orphan sweep. For a large store, page with `lob.ListAfter[File](ctx, db, "Content", afterID, limit)` (keyset paging: pass the last id of a page as the next `afterID`; a short page is the last), or stream with `for o, err := range lob.Objects[File](ctx, db, "Content")`, which delivers a read error as the final pair.
- **Versioning.** `lob.NewVersion(ctx, db, &row, "Content", lob.WithLabel("v1"))` snapshots the current content as an immutable version; `lob.ListVersions` enumerates them, `lob.OpenVersion(…, n)` reads one back. Bound history with a retention policy — `lob.SetRetention(ctx, db, &row, "Content", lob.RetentionPolicy{KeepVersions: 5})`, `lob.Prune` to enforce it now, or set the default at allocation with the `lob.WithRetention(lob.RetentionPolicy{…})` option (local sessions only: a remote `WriteFrom` rejects it, like `WithCompression`).
- **Deduplication.** Tag a field `lob:"dedup"` (or set it per database with `orm.WithLOBDedup`) to enable content-addressed block dedup for its store: objects (and versions/clones) that share identical, full-chunk, compressed blocks store them once. It is a store-wide setting fixed at the store's first open.
- **Compression utility.** `lob.Compress(b, orm.CompressionBest)` / `lob.Decompress(b, maxSize)` expose the store's byte compression for compressing your own small values to put in an ordinary column — self-describing output (incompressible input falls back to verbatim), independent of the streaming machinery. (This is byte compression, not a [field codec](field-codecs.md) — for transparent per-column encode/decode use the `codec:` tag.) A non-positive `maxSize` means no decompression cap.

## Transactions

By default a content write commits on its own pooled connection, **outside** any ORM transaction — so streamed content survives an ORM-transaction rollback and vice versa, and the natural pattern is *stream the bytes, then commit the metadata*. When you need the row write and the content write to be **atomic**, use `lob.InTx`: it pins one connection and runs both on a single transaction, so they commit or roll back together.

```go
err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
	f := &File{Path: "/a"}
	if err := orm.NewRepo[File](tx.Session()).Create(ctx, f); err != nil {
		return err
	}
	w, err := lob.OpenWriterTx(ctx, tx, f, "Content")
	if err != nil {
		return err
	}
	_, err = w.WriteAt(data, 0)
	return err // a returned error rolls back BOTH the row and the content
})
```

`InTx` begins with `BEGIN IMMEDIATE`, taking the database's write lock up front, so a callback that reads and then writes waits for a concurrent writer under the busy timeout instead of failing mid-transaction. If `ctx` is canceled while the callback runs, `InTx` still rolls the transaction back before returning the pinned connection to the pool; if that rollback fails, the connection is discarded rather than reused. A rollback also puts the object id of every row passed to `OpenWriterTx`, `WriteFromTx` or `DropTx` back to its value before the transaction (zero for an object allocated inside it), so retrying with the same struct allocates a fresh object instead of addressing one the rollback freed; other fields the callback set, such as a primary key an insert filled in, keep their values. If `COMMIT` itself returns an error, `InTx` returns it and leaves the object ids matching what the database holds: restored when the transaction did not commit, kept when it did. Re-read the rows before retrying in that case. Run `AutoMigrate` before the first `InTx` (so the store is provisioned) and keep the pool above one connection (the default), since the transaction holds one for its duration. `lob.DropTx` deletes a row's content inside the transaction, for an atomic row+content delete.

## Lifecycle

A few properties follow from the engine borrowing a pooled connection per operation, and are worth designing around:

- **Content writes are not part of the ORM transaction by default.** A plain `lob.OpenWriter` write commits on its own connection (see [Transactions](#transactions) above); use `lob.InTx` when the row and the content must be atomic.
- **Free content on hard-delete.** Deleting the row does not delete its content. Call `lob.Drop` when you hard-delete a row — typically from a `BeforeDelete` hook on the model. A soft-deleted row keeps its content, so `Restore` still has it; only a hard delete should drop.
- **Allocation is leak-tolerant.** The id is allocated on the first write and persisted by a follow-up update; a crash in that narrow window leaves an orphaned content object — wasted space, never corruption — and `OpenWriter` already best-effort-frees the object if the persist fails.
- **Renaming the table doesn't move the store.** The store is named after the table, so `AutoMigrate` refuses to adopt a previous table name (`PreviousTableNames` / `WithPreviousTableNames`) while a store exists under the previous table's name (or an empty current table's), before touching anything. Rename the table and its store together in a reviewable migration. A table adopted before any store was provisioned is fine: `AutoMigrate` provisions the store under the new name.
- **The import is required.** A model with a large-object field that is migrated without importing `liteorm.org/dialect/sqlite/lob` fails `AutoMigrate` loudly, naming the missing import, rather than silently skipping the content store.

## See also

- The runnable `examples/largeobjects` shows store, range-read, checksum-by-streaming, and delete end to end.
- For *small* binary values that fit in memory, a plain `[]byte` field is simpler — reach for a large object only when the content is big or grows.
- Over [quicSQL](quicsql.md) (remote SQLite), objects move whole: see [Remote feature scope](quicsql.md#remote-feature-scope) for the calls that work.
