package sqlite

import (
	"fmt"
	"maps"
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

// parseFileURI returns the gosqlite.Config a file: URI describes, with the
// recommended pragma preset; the driver parameters Config has no field for go
// in its URIParams.
//
// The path is percent-decoded; an authority, if present, must be empty or
// "localhost". mode, cache, vfs and _txlock become the Config fields of those
// names. A pragma the URI sets, through _pragma or a shorthand flag such as
// _journal_mode or _fk, replaces the preset's value for it. A parameter other
// than _pragma has one value: repeating the same value is harmless, a different
// one is an error, and so is setting both _loc and _timezone, two names of one
// parameter. Every other parameter is passed to the driver as written, which
// validates it: _strict=1 is added unless the URI sets _strict, so the driver
// rejects a parameter it does not know rather than ignoring it.
func parseFileURI(dsn string) (gosqlite.Config, error) {
	rest, _ := cutFileScheme(dsn)
	rest, _, _ = strings.Cut(rest, "#")
	rawPath, rawQuery, _ := strings.Cut(rest, "?")
	if auth, ok := strings.CutPrefix(rawPath, "//"); ok {
		host, p, _ := strings.Cut(auth, "/")
		if host != "" && host != "localhost" {
			return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI authority %q is not localhost", host)
		}
		rawPath = "/" + p
	}
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI path: %w", err)
	}
	if path == "" {
		return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI %q names no database", dsn)
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI query: %w", err)
	}
	cfg := gosqlite.Config{Path: path, Pragmas: gosqlite.RecommendedPragmas()}
	for _, key := range slices.Sorted(maps.Keys(q)) {
		vs := q[key]
		if key == gosqlite.FlagPragma {
			continue
		}
		if slices.ContainsFunc(vs, func(v string) bool { return v != vs[0] }) {
			return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI sets %s to different values: %q", key, vs)
		}
		switch key {
		case "mode":
			cfg.Mode = gosqlite.AccessMode(vs[0])
		case "cache":
			cfg.Cache = gosqlite.CacheMode(vs[0])
		case "vfs":
			cfg.VFS = vs[0]
		case gosqlite.FlagTxLock:
			cfg.TxLock = vs[0]
		default:
			q[key] = vs[:1]
			continue
		}
		q.Del(key)
	}
	if q.Has(gosqlite.FlagLoc) && q.Has(gosqlite.FlagTimezone) {
		return gosqlite.Config{}, fmt.Errorf("sqlite: file: URI sets both %s and %s, two names of one parameter", gosqlite.FlagLoc, gosqlite.FlagTimezone)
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
	cfg.URIParams = q
	return cfg, nil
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
