package sqlite

import (
	"testing"

	gosqlite "gosqlite.org"
)

func TestParseFileURI(t *testing.T) {
	preset := gosqlite.RecommendedPragmas()
	cases := []struct {
		dsn    string
		path   string
		mode   gosqlite.AccessMode
		cache  gosqlite.CacheMode
		txlock string
		params string
		noWAL  bool
	}{
		{dsn: "file:app.db", path: "app.db", params: "_strict=1"},
		{dsn: "file:///abs/my%20app.db", path: "/abs/my app.db", params: "_strict=1"},
		{dsn: "file://localhost/abs/app.db#frag", path: "/abs/app.db", params: "_strict=1"},
		{dsn: "file:app.db?mode=ro&cache=shared&_txlock=deferred", path: "app.db", mode: gosqlite.ModeReadOnly, cache: gosqlite.CacheShared, txlock: "deferred", params: "_strict=1"},
		{dsn: "file:app.db?_pragma=main.Journal_Mode=DELETE&_strict=0", path: "app.db", params: "_pragma=main.Journal_Mode%3DDELETE&_strict=0", noWAL: true},
		{dsn: "file:app.db?_journal=MEMORY&_time_format=sqlite", path: "app.db", params: "_journal=MEMORY&_strict=1&_time_format=sqlite", noWAL: true},
		{dsn: "file:app.db?_timezone=UTC&_timezone=UTC&mode=ro&mode=ro", path: "app.db", mode: gosqlite.ModeReadOnly, params: "_strict=1&_timezone=UTC"},
		{dsn: "file::memory:", path: ":memory:", params: "_strict=1"},
	}
	for _, c := range cases {
		cfg, err := parseFileURI(c.dsn)
		if err != nil {
			t.Errorf("%s: %v", c.dsn, err)
			continue
		}
		if cfg.Path != c.path || cfg.Mode != c.mode || cfg.Cache != c.cache || cfg.TxLock != c.txlock {
			t.Errorf("%s: path %q mode %q cache %q txlock %q", c.dsn, cfg.Path, cfg.Mode, cfg.Cache, cfg.TxLock)
		}
		if got := cfg.URIParams.Encode(); got != c.params {
			t.Errorf("%s: params %q, want %q", c.dsn, got, c.params)
		}
		if wantWAL := !c.noWAL; (cfg.Pragmas.JournalMode == preset.JournalMode) != wantWAL {
			t.Errorf("%s: journal mode %q", c.dsn, cfg.Pragmas.JournalMode)
		}
		if cfg.Pragmas.BusyTimeout != preset.BusyTimeout || !cfg.Pragmas.ForeignKeys {
			t.Errorf("%s: preset busy_timeout/foreign_keys dropped: %+v", c.dsn, cfg.Pragmas)
		}
	}
	for _, dsn := range []string{
		"file://example.com/app.db",
		"file:?mode=memory",
		"file:app.db?mode=ro&mode=rw",
		"file:app.db?_timezone=UTC&_timezone=Europe/Paris",
		"file:app.db?_loc=UTC&_timezone=UTC",
		"file:app.db?%zz",
		"file:app%zz.db",
	} {
		if _, err := parseFileURI(dsn); err == nil {
			t.Errorf("%s: accepted", dsn)
		}
	}
}
