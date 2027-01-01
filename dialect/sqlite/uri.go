package sqlite

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	gosqlite "gosqlite.org"
	"liteorm.org/dialect/sqlite/internal/plainpath"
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

// uriParameters are the names a file: URI can set: SQLite's own, then the driver's.
var uriParameters = []string{
	"mode", "cache", "vfs", "immutable", "psow", "nolock",
	gosqlite.FlagPragma, gosqlite.FlagTxLock, gosqlite.FlagStrict, gosqlite.FlagMutex, gosqlite.FlagStmtCacheSize,
	gosqlite.FlagLoc, gosqlite.FlagTimezone, gosqlite.FlagTimeFormat, gosqlite.FlagTimeIntegerFormat,
	gosqlite.FlagIntToTime, gosqlite.FlagTextToTime,
	gosqlite.FlagForeignKeys, gosqlite.FlagFK, gosqlite.FlagBusyTimeout, gosqlite.FlagTimeout,
	gosqlite.FlagJournalMode, gosqlite.FlagJournal, gosqlite.FlagSynchronous, gosqlite.FlagSync,
	gosqlite.FlagLockingMode, gosqlite.FlagLocking, gosqlite.FlagSecureDelete,
	gosqlite.FlagRecursiveTriggers, gosqlite.FlagRT, gosqlite.FlagCacheSize,
	gosqlite.FlagAutoVacuum, gosqlite.FlagVacuum, gosqlite.FlagDeferForeignKeys, gosqlite.FlagDeferFK,
	gosqlite.FlagIgnoreCheckConstraints, gosqlite.FlagCaseSensitiveLike, gosqlite.FlagCSLike,
	gosqlite.FlagQueryOnly, gosqlite.FlagWritableSchema,
}

// checkPlainPath returns an error for a DSN that is a plain path with parameters behind it,
// which would open, and create, a file of that whole name. The error gives the file: URI that
// sets them, under the names that work there: the driver's begin with an underscore.
func checkPlainPath(dsn string) error {
	path, query, ok := plainpath.Cut(dsn)
	if !ok {
		return nil
	}
	var params, unknown []string
	for p := range strings.SplitSeq(query, "&") {
		name, value, _ := strings.Cut(p, "=")
		switch {
		case p == "":
			continue
		case slices.Contains(uriParameters, name):
		case slices.Contains(uriParameters, "_"+name):
			name = "_" + name
		default:
			unknown = append(unknown, name)
			continue
		}
		params = append(params, name+"="+strings.ReplaceAll(value, "#", "%23"))
	}
	uri := pathURI(path)
	if len(params) > 0 {
		uri += "?" + strings.Join(params, "&")
	}
	msg := fmt.Sprintf("sqlite: open %q: a plain path takes no parameters, they would become part of the file's name; use %q", dsn, uri)
	if len(unknown) > 0 {
		msg += fmt.Sprintf(", which leaves out what no parameter is called: %s (_pragma=name(value) sets a pragma)", strings.Join(unknown, ", "))
	}
	if _, err := os.Stat(dsn); err == nil {
		msg += fmt.Sprintf("; the file that has this whole name is %q", pathURI(dsn))
	}
	return errors.New(msg)
}

// pathURI returns the file: URI of path, without parameters.
func pathURI(path string) string {
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(path)
	if strings.HasPrefix(path, "//") {
		escaped = "//" + escaped // else what follows the slashes would be an authority
	}
	return uriScheme + escaped
}

// busyTimeout returns the busy timeout that cfg sets, in its pragmas or as a URI parameter,
// or 0.
func busyTimeout(cfg gosqlite.Config) time.Duration {
	values := slices.Concat(cfg.URIParams[gosqlite.FlagBusyTimeout], cfg.URIParams[gosqlite.FlagTimeout])
	for _, p := range cfg.URIParams[gosqlite.FlagPragma] {
		if pragmaName(p) == gosqlite.PragmaBusyTimeout {
			values = append(values, strings.Trim(p[strings.IndexAny(p, "(=")+1:], " )"))
		}
	}
	timeout := cfg.Pragmas.BusyTimeout
	for _, v := range values {
		if ms, err := strconv.Atoi(v); err == nil {
			timeout = time.Duration(ms) * time.Millisecond
		}
	}
	return timeout
}
