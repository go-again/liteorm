// Package vault opens a SQLite database stored in a gosqlite.org/vfs/vault
// container: a single file that is, independently, compressed and/or encrypted
// at rest. The default Open is LIVE — the database is queried in place, nothing
// is ever written to disk in a weaker form than configured, and durability is
// per transaction (a crash leaves the last committed state intact). Use the
// returned *liteorm.DB exactly like one from sqlite.Open: query, orm, and
// migrations all work above it.
//
//	db, err := vault.Open(ctx, "app.db") // compressed, live, per-transaction durable
//	// or, compressed AND encrypted (32-byte Adiantum / 64-byte AES-XTS key):
//	// db, err := vault.OpenConfig(ctx, cfg, vault.Options{Level: vault.CompressionBest, Key: key})
//	if err != nil {
//		return err
//	}
//	defer db.Close()
//
// Compression and encryption are independent: Level alone compresses, Key (or
// Options.Recipients, for multi-recipient access via gosqlite.org/crypto/keyring)
// alone encrypts, both does both, neither is a plain container. Derive a key from
// a passphrase with gosqlite.org/vfs/crypto's DeriveKey. Key and Recipients are
// create-time and mutually exclusive.
//
// As with sqlite.Open, a read-write transaction begins with BEGIN IMMEDIATE
// unless gosqlite.Config.TxLock says otherwise, and a read-only transaction
// begins deferred.
//
// OpenSnapshot is the archival/distribution model: the file is inflated to a
// plaintext working copy for the session and recompressed at Close, so durability
// is per session and the working copy is plaintext on disk (NOT at-rest
// encryption). Prefer the live Open for anything long-lived.
//
// Reclaiming space is a manual maintenance op (the container plateaus but does
// not shrink mid-session, and plain VACUUM would roughly double the file). Call
// the gosqlite.org/vfs/vault functions directly: online Trim and
// CompactLogicalOnline take the file path, and Checkpoint also takes the open
// *gosqlite.DB, which sqlite.Native returns for the *liteorm.DB; offline Compact /
// CompactLogical take the gosqlite.Config and Options you open with; Pack /
// Unpack, Snapshot, and the keyring ops Rekey / Rewrap / Members take paths.
package vault

import (
	"context"
	"fmt"

	gosqlite "gosqlite.org"
	gvault "gosqlite.org/vfs/vault"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/plainpath"
)

// Options configures a vault database. It re-exports gosqlite.org/vfs/vault's
// Options so the common case (Level + Key) needs only this package's import; set
// Recipients/Masters for the multi-recipient/keyring features.
type Options = gvault.Options

// Compression is the at-rest compression level, re-exported from
// gosqlite.org/vfs/vault. CompressionNone (the zero value) stores pages raw.
type Compression = gvault.Compression

// Compression levels, re-exported from gosqlite.org/vfs/vault, from no
// compression to the most reduction.
const (
	CompressionNone    = gvault.CompressionNone    // pages stored raw (the zero value)
	CompressionFastest = gvault.CompressionFastest // lowest latency, least reduction
	CompressionFast    = gvault.CompressionFast    // faster than the default, less reduction
	CompressionDefault = gvault.CompressionDefault // balanced; what Open uses
	CompressionBetter  = gvault.CompressionBetter  // more reduction than the default, slower
	CompressionBest    = gvault.CompressionBest    // most reduction, slowest
)

// Open opens a live vault database at path, compressed at the default level, with
// the recommended pragma preset. For encryption, a non-default level or other pragmas, use
// OpenConfig; a path with the parameters of a DSN, "?name=value", is an error. ctx governs the open as described there.
func Open(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := checkPath("Open", path); err != nil {
		return nil, err
	}
	return OpenConfig(ctx, gosqlite.Config{
		Path:    path,
		Pragmas: gosqlite.RecommendedPragmas(),
	}, Options{Level: CompressionDefault}, opts...)
}

// OpenConfig opens a live vault database from a full gosqlite.Config plus
// Options. The container is queried in place and is durable per transaction;
// cfg.Path must be on disk (in-memory is rejected) and cfg.VFS must be empty.
// The vault applies page_size, mmap_size, journal_mode, auto_vacuum and
// busy_timeout itself, so cfg.Pragmas.Extra and cfg.URIParams must not set them:
// use the cfg.Pragmas fields, and Options.PageSize for the page size.
//
// ctx bounds the open, as gosqlite.org/vfs/vault's Open describes, and nothing
// after it. A ctx that is already done fails OpenConfig before the container is
// opened or created, with an error matching ctx.Err(). Loading an existing
// container stops between its reads when ctx ends, and the first connection
// and its setup statements run under ctx; a single read, the key resolution
// and a new container's initialization run to completion once begun. On an
// error the VFS is unregistered and cfg.VFSCloser closed.
func OpenConfig(ctx context.Context, cfg gosqlite.Config, vopts Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	g, err := gvault.Open(ctx, withDefaultTxLock(cfg), vopts)
	if err != nil {
		return nil, err
	}
	return sqlite.WrapNative(g, opts...), nil
}

// OpenSnapshot opens a vault database at path in the snapshot model — inflated to
// a plaintext working copy for the session and recompressed at Close. Durability
// is per session and the working copy is plaintext, so this is for archival /
// distribution / open-modify-close tooling, not a long-lived or crash-critical
// database; prefer Open. Compressed at the default level; use OpenSnapshotConfig
// for a non-default level or a TempDir. ctx governs the open as described there.
func OpenSnapshot(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := checkPath("OpenSnapshot", path); err != nil {
		return nil, err
	}
	return OpenSnapshotConfig(ctx, gosqlite.Config{
		Path:    path,
		Pragmas: gosqlite.RecommendedPragmas(),
	}, Options{Level: CompressionDefault}, opts...)
}

// OpenSnapshotConfig opens a snapshot-model vault database from a full
// gosqlite.Config plus Options. See OpenSnapshot for the per-session-durability,
// plaintext-working-copy semantics; Options.MaxInflatedSize caps inflation when
// opening a file from an untrusted source.
//
// ctx bounds the open and nothing after it. A ctx that is already done fails
// OpenSnapshotConfig before anything is read, created or inflated, with an
// error matching ctx.Err(). Inflation stops between chunks when ctx ends; the
// working copy is then removed and cfg.Path is left exactly as it was. The
// first connection to the working copy runs under ctx.
func OpenSnapshotConfig(ctx context.Context, cfg gosqlite.Config, vopts Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	g, err := gvault.OpenSnapshot(ctx, withDefaultTxLock(cfg), vopts)
	if err != nil {
		return nil, err
	}
	return sqlite.WrapNative(g, opts...), nil
}

// checkPath returns an error for a path with the parameters of a DSN behind it, which would
// become part of the container's name. opener is the function that was given it.
func checkPath(opener, path string) error {
	if _, _, ok := plainpath.Cut(path); ok {
		return fmt.Errorf("vault: %s: the path %q has parameters, which would become part of the file's name; %sConfig sets them, and takes a path as it is", opener, path, opener)
	}
	return nil
}

// withDefaultTxLock returns cfg with TxLock set to "immediate", the lock mode
// sqlite.Open uses, when the caller left it empty.
func withDefaultTxLock(cfg gosqlite.Config) gosqlite.Config {
	if cfg.TxLock == "" {
		cfg.TxLock = "immediate"
	}
	return cfg
}
