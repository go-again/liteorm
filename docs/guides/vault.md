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
- **`Writers`** (with `WriteAs` on the connection that writes) turns on authenticated mode: every commit is signed by a writer and verified on open, so a recipient that is not a writer can only read. It requires `Masters`.
- **`Authenticate`** makes an encrypted container tamper-evident without writer keys: every commit carries an HMAC derived from the data key, and a modified or partly rolled-back file is refused. Set it at create **and on every reopen** (see [below](#reopening-an-authenticated-vault)). It is not anti-replay: a complete earlier image still opens. `Anchor` adds an external monotonic counter that rejects such a rollback.

### Reopening an authenticated vault

The container records that it is authenticated, so an intact file is verified on every open, and later commits keep its chain valid, even when the reopen leaves `Authenticate` out. What the option adds on a reopen is the demand itself: that record is a plain flag, which someone without the key can clear to turn the verification off. With `Authenticate` set, a container whose flag is clear, stripped or never set, is refused with an error matching `ErrUnauthorized` from `gosqlite.org/vfs/vault`. Without it, such a file may open. A vault with `Masters` or `Writers` is checked against the `Masters` you pass at open and needs no repeated `Authenticate`.

```go
opts := vault.Options{Key: key, Authenticate: true} // the same options at create and on every reopen
db, err := vault.OpenConfig(ctx, gosqlite.Config{Path: "app.db", Pragmas: gosqlite.RecommendedPragmas()}, opts)
switch {
case errors.Is(err, gvault.ErrUnauthorized): // import gvault "gosqlite.org/vfs/vault"
	// not authenticated: stripped, or created without Authenticate
case errors.Is(err, gvault.ErrTampered):
	// the container's directory or root was modified
}
```

Match on both sentinels, but don't rely on them to catch every kind of damage: `ErrTampered` reports a modified container directory or root. A modified page is reported when it is read, at open or by a later query, as SQLite's own "database disk image is malformed" or "file is not a database" error. Treat any such error on an authenticated vault as a damaged or altered file.

A vault without `Authenticate` or `Writers` keeps confidentiality only, like [`OpenEncrypted`](encryption.md#constraints).

## Live vs snapshot

`vault.Open` is the **live** model and the right default for anything long-lived: the container is read and written in place, durable per transaction. `vault.OpenSnapshot` is the **archival** model — the file is inflated to a plaintext working copy for the session and recompressed at `Close`, so durability is per session and the working copy is plaintext on disk (so it is *not* at-rest encryption). Reach for snapshot only for distribution / open-modify-close tooling; prefer live `Open` otherwise. When the file comes from an untrusted source, set `Options.MaxInflatedSize` with `vault.OpenSnapshotConfig`: inflation past that many bytes fails instead of filling the disk from a small crafted file.

## Reclaiming space

A live container plateaus in size but does not shrink on its own, and a plain `VACUUM` would roughly double the file — so reclaiming is a deliberate maintenance step. LiteORM doesn't wrap these calls; use the `gosqlite.org/vfs/vault` functions directly:

- **Online, on the open database:** `Trim(path, maxBytes)` and `CompactLogicalOnline(path)` take the file path; `Checkpoint(g, path)` also takes the open `*gosqlite.DB`, which `sqlite.Native(db)` returns for the `*liteorm.DB`.
- **Offline, with the database closed:** `Compact(cfg, opts)` and `CompactLogical(cfg, opts)` take the same `gosqlite.Config` and `vault.Options` you open with; `Pack` / `Unpack` and `Snapshot` (a re-sealed copy) take paths and options.
- **Key and access management, with the database closed:** `Rekey`, `Rewrap` and `Members` take the path and a keyring identity.

```go
import (
	gvault "gosqlite.org/vfs/vault"
	"liteorm.org/dialect/sqlite"
)

g, _ := sqlite.Native(db) // the *gosqlite.DB under a vault *liteorm.DB
reclaimed, err := gvault.Checkpoint(g, "app.db")
```

## See also

- `examples/vault` — write rows into a compressed + encrypted live container, observe it is a fraction of the logical size with no plaintext on disk, reopen with the key, and watch the wrong key fail.
- [At-rest encryption](encryption.md) — `sqlite.OpenEncrypted`, the lighter single-key page-encryption VFS, when you want encryption without the container (no format change, smallest dependency footprint). Vault is the answer when you also want compression, multi-recipient access, or tamper-evidence.
- [Large objects](large-objects.md) — for big *values* inside a database rather than compressing the whole file.
