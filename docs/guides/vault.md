# Compressed & encrypted databases (vault)

The `liteorm.org/dialect/sqlite/vault` package stores a SQLite database in a [gosqlite.org/vfs/vault](https://pkg.go.dev/gosqlite.org/vfs/vault) container — a single file that is, independently, compressed and/or encrypted at rest. The database is queried **live, in place**: nothing is ever written to disk in a weaker form than configured, and durability is **per transaction** (a crash leaves the last committed state intact). Use the returned `*liteorm.DB` exactly like one from `sqlite.Open` — `query`, `orm`, and migrations all work above it, and read-write transactions begin with `BEGIN IMMEDIATE` unless `gosqlite.Config.TxLock` says otherwise.

```go
import "liteorm.org/dialect/sqlite/vault"

db, err := vault.Open(ctx, "app.db") // compressed at the default level, live
if err != nil {
	return err
}
defer db.Close()
orm.AutoMigrate[Note](ctx, db)
orm.NewRepo[Note](db).Create(ctx, &Note{…})
```

## Compression and encryption are independent

`vault.OpenConfig` takes a full `gosqlite.Config` plus `vault.Options`. Set `Level` to compress, `Key` (or `Recipients`) to encrypt, both for both, neither for a plain container:

```go
db, err := vault.OpenConfig(
	ctx,
	gosqlite.Config{Path: "app.db", Pragmas: gosqlite.RecommendedPragmas()},
	vault.Options{Level: vault.CompressionBest, Key: key}, // compressed AND encrypted
)
```

The compression ladder is `CompressionFastest` → `Fast` → `Default` → `Better` → `Best` (LZ4 at the low end, zstd higher), and `CompressionNone` (the zero value) stores pages raw. Compression composes with encryption in the correct order — pages are compressed first, then encrypted.

`Key` is the raw cipher key: 32 bytes for the default Adiantum cipher, 64 bytes for AES-XTS. Derive one from a passphrase with `gosqlite.org/vfs/crypto`'s `DeriveKey`. For shared access without a single shared key, set `Options.Recipients` — a random data key is wrapped per recipient via `gosqlite.org/crypto/keyring`, and any holder of a matching identity (passed in `Options.Identities`) can open the database; `Key` and `Recipients` are create-time and mutually exclusive.

The vault applies `page_size`, `mmap_size`, `journal_mode`, `auto_vacuum` and `busy_timeout` itself and refuses them in `Pragmas.Extra` and `URIParams`. Set them with the fields of `gosqlite.Config.Pragmas`, and the page size with `Options.PageSize`.

## Access control and tamper evidence

`vault.Options` is gosqlite's `vault.Options`; these fields go beyond plain encryption, and the [`gosqlite.org/vfs/vault`](https://pkg.go.dev/gosqlite.org/vfs/vault) docs describe each in full:

- **`Masters`** (with `SignWith` at create) pins administrator keys: only a master can change the recipient list, and on open a keyslot no trusted master signed is rejected. Without masters any recipient can administer.
- **`Writers`** (with `WriteAs` on the connection that writes) turns on authenticated mode: every commit is signed by a writer and verified on open, so a recipient that is not a writer can only read. It requires `Masters` and is refused beside `Key`, and a `WriteAs` that is not one of the writers fails the open with `ErrReadOnlyRecipient`.
- **`Authenticate`** makes an encrypted container tamper-evident without writer keys: every commit carries an HMAC derived from the data key, and a modified or partly rolled-back file is refused, its `-wal` and rollback journal included. Set it at create **and on every reopen** (see [below](#reopening-an-authenticated-vault)). In WAL mode it needs `synchronous` at `FULL` or `EXTRA`, SQLite's default, which `RecommendedPragmas` keeps; a lower level fails the open. It is not anti-replay: a complete earlier image still opens. `Anchor` adds an external monotonic counter that rejects such a rollback.

### Reopening an authenticated vault

The root of every encrypted container carries an HMAC under a key derived from the data key, and it covers the record that the container is authenticated. So an open with the key verifies an authenticated container, and refuses one whose record was cleared, whether or not the reopen sets `Authenticate`. What the option adds on a reopen is a check the HMAC can't make: the HMAC proves who wrote a container, not which file it is. If the file once had an unauthenticated image under the same key (before `Snapshot` converted it, say), someone without the key can put that image back, and only `Authenticate` refuses it. A vault with `Masters` or `Writers` is checked against the `Masters` you pass at open and needs no repeated `Authenticate`.

```go
opts := vault.Options{Key: key, Authenticate: true} // the same options at create and on every reopen
db, err := vault.OpenConfig(ctx, gosqlite.Config{Path: "app.db", Pragmas: gosqlite.RecommendedPragmas()}, opts)
switch {
case errors.Is(err, gvault.ErrTampered): // import gvault "gosqlite.org/vfs/vault"
	// changed without the key: a page, the directory, the root or a keyslot
case errors.Is(err, gvault.ErrNotAuthenticated):
	// intact but not authenticated: created without Authenticate, or an earlier image put back
case errors.Is(err, gvault.ErrUnauthorized):
	// signed by a key you don't trust: a keyslot no master signed, a commit no writer signed
}
```

Each error means one thing. `ErrTampered` matches at open and when a query reads a damaged page, on every connection. In a container without `Authenticate` a corrupt page fails as SQLite's `SQLITE_IOERR_DATA`. Three limits:

- A connection the pool opens later reports `ErrUnauthorized` and `ErrNotAuthenticated` as a bare SQLite error 14 (cannot open). The first open returns them typed.
- A newest root with a bad checksum counts as an interrupted commit, so the previous commit opens. An `Anchor` catches that rollback.
- Damage to a keyslot can't always be named: with `Masters` pinned it can read as `ErrUnauthorized`, and a damaged wrapped key as `ErrNoIdentity`.

A vault without `Authenticate` or `Writers` keeps confidentiality only, like [`OpenEncrypted`](encryption.md#constraints).

## Live vs snapshot

`vault.Open` is the **live** model and the right default for anything long-lived: the container is read and written in place, durable per transaction. `vault.OpenSnapshot` is the **archival** model — the file is inflated to a plaintext working copy for the session and recompressed at `Close`, so durability is per session and the working copy is plaintext on disk (so it is *not* at-rest encryption). Reach for snapshot only for distribution / open-modify-close tooling; prefer live `Open` otherwise. When the file comes from an untrusted source, set `Options.MaxInflatedSize` with `vault.OpenSnapshotConfig`: inflation past that many bytes fails instead of filling the disk from a small crafted file.

A vault is open in one process at a time. Another process's open, or an offline operation on the file, fails with `ErrBusy` from `gosqlite.org/vfs/vault`, and so does a read-write open beside a read-only one in the same process, or an open while `CompactLogical` runs. Route every access to a container through one process.

## Reclaiming space

A live container plateaus in size but does not shrink on its own, and a plain `VACUUM` would roughly double the file — so reclaiming is a deliberate maintenance step. LiteORM doesn't wrap these calls; use the `gosqlite.org/vfs/vault` functions directly:

- **Online, on the open database:** `Trim(path, maxBytes)` and `CompactLogicalOnline(path)` take the file path; `Checkpoint(g, path)` also takes the open `*gosqlite.DB`, which `sqlite.Native(db)` returns for the `*liteorm.DB`.
- **Offline, with the database closed:** `Compact(cfg, opts)` and `CompactLogical(cfg, opts)` take the same `gosqlite.Config` and `vault.Options` you open with; `Pack` / `Unpack` and `Snapshot` (a re-sealed copy) take paths and options. `CompactLogical` and `Snapshot` refuse a file with a `-wal` left beside it: open and close the database first, so the `-wal` is checkpointed.
- **Key and access management, with the database closed:** `Rekey`, `Rewrap` and `Members` take the path and a keyring identity.

```go
import (
	gvault "gosqlite.org/vfs/vault"
	"liteorm.org/dialect/sqlite"
)

g, _ := sqlite.Native(db) // the *gosqlite.DB under a vault *liteorm.DB
reclaimed, err := gvault.Checkpoint(g, "app.db")
```

## Upgrading the container format

When the container format changes, a file in the older format is refused with "vault: unsupported container version" and left unchanged. No reader for an older format is kept, since one would let someone without the key downgrade a file to it. Export each vault before you upgrade, with the release that wrote it: `gosqlite.Serialize(ctx, g.DB)`, on the `*gosqlite.DB` that `sqlite.Native` returns, gives the database as an ordinary SQLite file, held in memory and unencrypted. After upgrading, write those bytes to a file and open it with `sqlite.Open`, open a new vault with `vault.OpenConfig` and the options you use, with the same `Options.PageSize`, and copy the file into the vault with gosqlite's online backup: borrow a connection from each side (`g.DB.Conn(ctx)`, then `Raw` and `gosqlite.AsConn`) and call `dst.Backup("main", src, "main")`, `Step(-1)` and `Finish()`.

## See also

- `examples/vault` — write rows into a compressed + encrypted live container, observe it is a fraction of the logical size with no plaintext on disk, reopen with the key, and watch the wrong key fail.
- [At-rest encryption](encryption.md) — `sqlite.OpenEncrypted`, the lighter single-key page-encryption VFS, when you want encryption without the container (no format change, smallest dependency footprint). Vault is the answer when you also want compression, multi-recipient access, or tamper-evidence.
- [Large objects](large-objects.md) — for big *values* inside a database rather than compressing the whole file.
