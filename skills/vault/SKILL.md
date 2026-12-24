---
name: vault
description: Use when storing a whole SQLite database compressed and/or encrypted at rest in a gosqlite vfs/vault container (live, per-transaction durable) — the liteorm.org/dialect/sqlite/vault package; distinct from per-object lob compression and from the lighter OpenEncrypted page cipher.
---

# Compressed & encrypted databases (vault)

Import `liteorm.org/dialect/sqlite/vault`. It stores a SQLite database in a gosqlite `vfs/vault` container — one file that is, independently, compressed and/or encrypted at rest. The database is queried **live in place** with **per-transaction durability** (a crash leaves the last committed state). The returned `*liteorm.DB` is used exactly like one from `sqlite.Open` (read-write transactions begin with `BEGIN IMMEDIATE` unless `gosqlite.Config.TxLock` is set).

```go
db, err := vault.Open(ctx, "app.db")  // compressed at the default level, live
if err != nil {
    return err
}
defer db.Close()
```

## Compression × encryption (independent)

```go
import gosqlite "gosqlite.org"

db, err := vault.OpenConfig(
    ctx,
    gosqlite.Config{Path: "app.db", Pragmas: gosqlite.RecommendedPragmas()},
    vault.Options{Level: vault.CompressionBest, Key: key}, // both; Level alone = compress, Key alone = encrypt
)
```

- Levels: `vault.CompressionNone|Fastest|Fast|Default|Better|Best`. `None` (zero value) stores raw. Compress-then-encrypt order.
- `Key` is the raw cipher key (32-byte Adiantum default / 64-byte AES-XTS); derive from a passphrase with `gosqlite.org/vfs/crypto`'s `DeriveKey`. For shared access use `Options.Recipients` (+ `Masters`/`Writers`, via `gosqlite.org/crypto/keyring`); `Key`/`Recipients` are mutually exclusive, create-time.

## Live vs snapshot

- `vault.Open` / `OpenConfig` — **live**, per-transaction durable, in place. The default; use for anything long-lived.
- `vault.OpenSnapshot` / `OpenSnapshotConfig` — **archival** model: inflated to a plaintext working copy for the session, recompressed at Close. Per-session durability, plaintext on disk (NOT at-rest encryption). For distribution / open-modify-close only. Opening a file from an untrusted source: set `Options.MaxInflatedSize` so a crafted file can't inflate without bound.

## Access control and tamper evidence

- `Masters` (+ `SignWith` at create): admin keys; only a master changes the recipient list, and an unsigned keyslot is rejected on open.
- `Writers` (+ `WriteAs` on the writing connection): every commit is writer-signed and verified; a non-writer recipient is read-only. Requires `Masters`, refused beside `Key`; a `WriteAs` that isn't a writer fails the open (`ErrReadOnlyRecipient`).
- `Authenticate`: tamper-evident commits (HMAC from the data key) without writer keys, `-wal` and journal included. Set it at create **and on every reopen**: any keyed open verifies an authenticated container and refuses a cleared flag, but only `Authenticate` refuses an earlier unauthenticated image of the file put back in its place (`errors.Is(err, gvault.ErrNotAuthenticated)`, `gvault` = `gosqlite.org/vfs/vault`). In WAL mode it needs `synchronous` `FULL`/`EXTRA` (the default, kept by `RecommendedPragmas`). Errors: `gvault.ErrTampered` = changed without the key (page, directory, root, keyslot), at open and at query, on every connection; `ErrUnauthorized` = signed by an untrusted key (keyslot without a master's signature, commit without a writer's); `ErrNotAuthenticated` as above. A later pool connection reports the last two as bare SQLite error 14. A newest root with a bad checksum opens the previous commit. Not anti-replay — add `Anchor` for that.
- Without `Authenticate`/`Writers`, a vault is confidential but not tamper-evident.
- One process per container: another process's open or offline op, a read-write open beside a read-only one, or an open during `CompactLogical` fails with `gvault.ErrBusy`.
- A newer container format refuses older files ("unsupported container version"), with no fallback reader: export before upgrading (`gosqlite.Serialize` on `sqlite.Native(db)`'s `.DB`), then open the bytes with `sqlite.Open`, a new vault with `vault.OpenConfig` (same options and `Options.PageSize`), and copy with `(*gosqlite.Conn).Backup("main", src, "main")` + `Step(-1)` + `Finish()` on connections borrowed via `Conn.Raw` + `gosqlite.AsConn`.

## Pitfalls

- A live container plateaus but doesn't shrink itself; **never run plain `VACUUM`** (≈doubles the file). Reclaim via the `gosqlite.org/vfs/vault` functions: online `Trim(path, max)`/`CompactLogicalOnline(path)`, and `Checkpoint(g, path)`, which also takes the `*gosqlite.DB` from `sqlite.Native(db)`; offline (closed) `Compact`/`CompactLogical(cfg, opts)` with the open-time config and options (`CompactLogical`/`Snapshot` refuse a leftover `-wal`: open and close first); plus `Pack`/`Unpack`, `Snapshot`, `Rekey`/`Rewrap`/`Members` on the closed file.
- For encryption **without** a container (no format change, lightest deps) use `sqlite.OpenEncrypted` instead — vault is for compression and/or multi-recipient/tamper-evident encryption.
- For compressing big *values* inside a database (not the whole file), use an `orm.LOB` field — see the large-objects skill.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/sqlite/vault. Example: `examples/vault`.
