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
// the recommended pragma preset. For encryption or a non-default level, use
// OpenConfig. ctx governs the open as described there.
func Open(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
	return OpenConfig(ctx, gosqlite.Config{
		Path:    path,
		Pragmas: gosqlite.RecommendedPragmas(),
	}, Options{Level: CompressionDefault}, opts...)
}

// OpenConfig opens a live vault database from a full gosqlite.Config plus
// Options. The container is queried in place and is durable per transaction;
// cfg.Path must be on disk (in-memory is rejected) and cfg.VFS must be empty.
//
// ctx governs the open at its two ends. A ctx that is already done fails
// OpenConfig before the container is opened or created, with an error matching
// ctx.Err(). Opening the container — registering its VFS, reading or creating
// the file, the first connection and its setup pragmas — is not interruptible
// once begun. A check statement then runs under ctx; if ctx has ended by then,
// or ends during it, OpenConfig closes the database, which unregisters the VFS,
// and returns ctx's error.
func OpenConfig(ctx context.Context, cfg gosqlite.Config, vopts Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("vault: open: %w", err)
	}
	g, err := gvault.Open(withDefaultTxLock(cfg), vopts)
	if err != nil {
		return nil, err
	}
	if err := g.PingContext(ctx); err != nil {
		_ = g.Close()
		return nil, fmt.Errorf("vault: open: %w", err)
	}
	return sqlite.Wrap(g, opts...), nil
}

// OpenSnapshot opens a vault database at path in the snapshot model — inflated to
// a plaintext working copy for the session and recompressed at Close. Durability
// is per session and the working copy is plaintext, so this is for archival /
// distribution / open-modify-close tooling, not a long-lived or crash-critical
// database; prefer Open. Compressed at the default level; use OpenSnapshotConfig
// for a non-default level or a TempDir. ctx governs the open as described there.
func OpenSnapshot(ctx context.Context, path string, opts ...liteorm.Option) (*liteorm.DB, error) {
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
// A ctx that is already done fails OpenSnapshotConfig before anything is read,
// created or inflated, with an error matching ctx.Err(). Inflating the working
// copy and opening it are not interruptible once begun, and a snapshot that has
// opened is returned rather than closed when ctx ends meanwhile: closing it
// would write the working copy back over cfg.Path.
func OpenSnapshotConfig(ctx context.Context, cfg gosqlite.Config, vopts Options, opts ...liteorm.Option) (*liteorm.DB, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("vault: open snapshot: %w", err)
	}
	g, err := gvault.OpenSnapshot(withDefaultTxLock(cfg), vopts)
	if err != nil {
		return nil, err
	}
	return sqlite.Wrap(g, opts...), nil
}

// withDefaultTxLock returns cfg with TxLock set to "immediate", the lock mode
// sqlite.Open uses, when the caller left it empty.
func withDefaultTxLock(cfg gosqlite.Config) gosqlite.Config {
	if cfg.TxLock == "" {
		cfg.TxLock = "immediate"
	}
	return cfg
}
