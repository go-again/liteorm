package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	gosqlite "gosqlite.org"
)

// uriScheme starts a SQLite URI filename (https://sqlite.org/uri.html).
const uriScheme = "file:"

// presetPragmaFlags maps each driver DSN flag that sets one of the preset's
// pragmas (see gosqlite.RecommendedPragmas) to that pragma's name.
var presetPragmaFlags = map[string]string{
	gosqlite.FlagJournalMode: gosqlite.PragmaJournalMode,
	gosqlite.FlagJournal:     gosqlite.PragmaJournalMode,
	gosqlite.FlagBusyTimeout: gosqlite.PragmaBusyTimeout,
	gosqlite.FlagTimeout:     gosqlite.PragmaBusyTimeout,
	gosqlite.FlagForeignKeys: gosqlite.PragmaForeignKeys,
	gosqlite.FlagFK:          gosqlite.PragmaForeignKeys,
}

// parseFileURI splits a file: URI into the gosqlite.Config it describes, with
// the recommended pragma preset, and the driver parameters Config does not
// model, which the caller appends to the DSN Config renders.
//
// The path is percent-decoded; an authority, if present, must be empty or
// "localhost". mode, cache, vfs and _txlock become the Config fields of those
// names. A pragma the URI sets, through _pragma or a shorthand flag such as
// _journal_mode or _fk, replaces the preset's value for it. Every other
// parameter is passed to the driver as written, which validates it: _strict=1
// is added unless the URI sets _strict, so the driver rejects a parameter it
// does not know rather than ignoring it.
func parseFileURI(dsn string) (gosqlite.Config, url.Values, error) {
	rest := strings.TrimPrefix(dsn, uriScheme)
	rest, _, _ = strings.Cut(rest, "#")
	rawPath, rawQuery, _ := strings.Cut(rest, "?")
	if auth, ok := strings.CutPrefix(rawPath, "//"); ok {
		host, p, _ := strings.Cut(auth, "/")
		if host != "" && host != "localhost" {
			return gosqlite.Config{}, nil, fmt.Errorf("sqlite: file: URI authority %q is not localhost", host)
		}
		rawPath = "/" + p
	}
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return gosqlite.Config{}, nil, fmt.Errorf("sqlite: file: URI path: %w", err)
	}
	if path == "" {
		return gosqlite.Config{}, nil, fmt.Errorf("sqlite: file: URI %q names no database", dsn)
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return gosqlite.Config{}, nil, fmt.Errorf("sqlite: file: URI query: %w", err)
	}
	cfg := gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()}
	for _, key := range []string{"mode", "cache", "vfs", gosqlite.FlagTxLock} {
		vs, ok := q[key]
		if !ok {
			continue
		}
		if slices.ContainsFunc(vs, func(v string) bool { return v != vs[0] }) {
			return gosqlite.Config{}, nil, fmt.Errorf("sqlite: file: URI sets %s to different values: %q", key, vs)
		}
		switch key {
		case "mode":
			cfg.Mode = gosqlite.AccessMode(vs[0])
		case "cache":
			cfg.Cache = gosqlite.CacheMode(vs[0])
		case "vfs":
			cfg.VFS = vs[0]
		default:
			cfg.TxLock = vs[0]
		}
		q.Del(key)
	}
	for _, p := range q[gosqlite.FlagPragma] {
		clearPresetPragma(&cfg.Pragmas, pragmaName(p))
	}
	for flag, name := range presetPragmaFlags {
		if q.Has(flag) {
			clearPresetPragma(&cfg.Pragmas, name)
		}
	}
	if !q.Has(gosqlite.FlagStrict) {
		q.Set(gosqlite.FlagStrict, "1")
	}
	return cfg, q, nil
}

// pragmaName returns the lower-case, unqualified name of a _pragma value
// ("main.journal_mode(WAL)" → "journal_mode").
func pragmaName(v string) string {
	name := strings.TrimSpace(v)
	if i := strings.IndexAny(name, "(= \t"); i >= 0 {
		name = name[:i]
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// clearPresetPragma unsets the preset's value for the named pragma, so the
// value a URI gives it is the only one applied.
func clearPresetPragma(p *gosqlite.Pragmas, name string) {
	switch name {
	case gosqlite.PragmaJournalMode:
		p.JournalMode = ""
	case gosqlite.PragmaBusyTimeout:
		p.BusyTimeout = 0
	case gosqlite.PragmaForeignKeys:
		p.ForeignKeys = false
	}
}

// openGosqlite opens cfg, with params, driver parameters cfg does not model,
// appended to the DSN cfg renders, and makes the first connection under ctx.
// The returned *gosqlite.DB does not own cfg.VFSCloser: the caller closes the
// returned closer, cfg.VFSCloser, after the DB. On error cfg.VFSCloser has been
// closed.
func openGosqlite(ctx context.Context, cfg gosqlite.Config, params url.Values) (*gosqlite.DB, io.Closer, error) {
	fail := func(err error) (*gosqlite.DB, io.Closer, error) {
		closeVFS(cfg)
		return nil, nil, err
	}
	if cfg.Path == "" {
		return fail(fmt.Errorf("sqlite: open: no database path"))
	}
	if err := cfg.Pragmas.Validate(); err != nil {
		return fail(err)
	}
	dsn := gosqlite.BuildDSN(cfg)
	if len(params) > 0 {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + params.Encode()
	}
	db, err := sql.Open(gosqlite.DriverName, dsn)
	if err != nil {
		return fail(fmt.Errorf("sqlite: open: %w", err))
	}
	if cfg.MaxOpenConns > 0 {
		db.SetMaxOpenConns(cfg.MaxOpenConns)
	}
	if cfg.MaxIdleConns > 0 {
		db.SetMaxIdleConns(cfg.MaxIdleConns)
	}
	if cfg.ConnMaxLifetime > 0 {
		db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	}
	// The first connection applies every pragma and parameter, so a rejected one
	// is an error from Open rather than from the first statement. The driver
	// checks ctx before it opens the file and interrupts the ping's statement
	// when ctx ends.
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return fail(fmt.Errorf("sqlite: open: %w", err))
	}
	return &gosqlite.DB{DB: db}, cfg.VFSCloser, nil
}
