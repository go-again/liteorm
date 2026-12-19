package migrate

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadNoTransactionDirectives(t *testing.T) {
	fsys := fstest.MapFS{
		// split format: per-direction header
		"001_idx.up.sql":   {Data: []byte("-- create concurrently\n-- liteorm:no-transaction\n\nCREATE INDEX CONCURRENTLY i ON t (a);")},
		"001_idx.down.sql": {Data: []byte("DROP INDEX i;")},
		// single file: header before the first marker covers both directions
		"002_both.sql": {Data: []byte("-- liteorm:no-transaction\n-- +goose Up\nPRAGMA foreign_keys=OFF;\n-- +goose Down\nPRAGMA foreign_keys=ON;")},
		// single file: directive at the top of one section covers that direction
		"003_down.sql": {Data: []byte("-- +goose Up\nCREATE TABLE b (y int);\n-- +goose Down\n-- liteorm:no-transaction\nDROP TABLE b;")},
		// goose's own opt-out covers the whole file
		"004_goose.sql": {Data: []byte("-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY j ON t (a);\n-- +goose Down\nDROP INDEX j;")},
		// sql-migrate's per-direction opt-out
		"005_sqlmigrate.sql": {Data: []byte("-- +migrate Up notransaction\nCREATE INDEX CONCURRENTLY k ON t (a);\n-- +migrate Down\nDROP INDEX k;")},
		// plain up-only file
		"006_plain.sql": {Data: []byte("-- liteorm:no-transaction\nVACUUM;")},
		// no directive at all
		"007_tx.sql": {Data: []byte("-- +goose Up\nCREATE TABLE c (z int);\n-- +goose Down\nDROP TABLE c;")},
		// case and spacing are tolerated like the goose markers
		"008_case.up.sql": {Data: []byte("--   LITEORM:NO-TRANSACTION  \nVACUUM;")},
	}
	migs, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		up, down bool
	}{
		{true, false}, {true, true}, {false, true}, {true, true}, {true, false}, {true, false}, {false, false}, {true, false},
	}
	if len(migs) != len(want) {
		t.Fatalf("got %d migrations, want %d", len(migs), len(want))
	}
	for i, w := range want {
		if migs[i].UpNoTx != w.up || migs[i].DownNoTx != w.down {
			t.Errorf("v%d %s: UpNoTx=%v DownNoTx=%v, want %v %v", migs[i].Version, migs[i].Name, migs[i].UpNoTx, migs[i].DownNoTx, w.up, w.down)
		}
	}
	// The sections still split correctly around the opt-out markers.
	if got := strings.TrimSpace(migs[4].Up); got != "CREATE INDEX CONCURRENTLY k ON t (a);" {
		t.Errorf("sql-migrate up = %q", got)
	}
	if got := strings.TrimSpace(migs[3].Down); got != "DROP INDEX j;" {
		t.Errorf("goose down = %q", got)
	}
}

func TestLoadLateNoTransactionDirective(t *testing.T) {
	for name, body := range map[string]string{
		"001_split.up.sql": "CREATE TABLE a (x int);\n-- liteorm:no-transaction\n",
		"002_single.sql":   "-- +goose Up\nCREATE TABLE b (y int);\n-- liteorm:no-transaction\n-- +goose Down\nDROP TABLE b;",
		"003_plain.sql":    "VACUUM;\n-- liteorm:no-transaction",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{name: {Data: []byte(body)}})
			if !errors.Is(err, errLateNoTx) || !strings.Contains(err.Error(), name) {
				t.Fatalf("Load = %v, want the late-directive error naming %s", err, name)
			}
		})
	}
}

func TestLoadRejectsUnknownLiteormDirective(t *testing.T) {
	for name, body := range map[string]string{
		"001_typo.up.sql":     "-- liteorm:notransaction\nVACUUM;",
		"002_unknown.up.sql":  "-- liteorm:transactional\nVACUUM;",
		"003_trailing.up.sql": "-- liteorm:no-transaction please\nVACUUM;",
		"004_single.sql":      "-- +goose Up\n-- liteorm:no_transaction\nVACUUM;",
		"005_after_sql.sql":   "VACUUM;\n-- liteorm:bogus",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{name: {Data: []byte(body)}})
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "-- liteorm:no-transaction") {
				t.Fatalf("Load = %v, want an unknown-directive error naming %s and the known directive", err, name)
			}
		})
	}
	// Trailing text is allowed after whitespace and a line comment.
	migs, err := Load(fstest.MapFS{"001_ok.up.sql": {Data: []byte("-- liteorm:no-transaction -- builds the index online\nVACUUM;")}})
	if err != nil || !migs[0].UpNoTx {
		t.Fatalf("Load = %+v, %v; want UpNoTx with a trailing comment", migs, err)
	}
}

func TestLoadDirectivePlacement(t *testing.T) {
	fsys := fstest.MapFS{
		// a block-comment header before the directive is still a header
		"001_block.up.sql": {Data: []byte("/*\n * Rebuild the users table.\n */\n-- liteorm:no-transaction\nVACUUM;")},
		// a comment preamble before the first marker may precede the directive
		"002_preamble.sql": {Data: []byte("-- Adds the users table.\n-- liteorm:no-transaction\n-- +goose Up\nVACUUM;\n-- +goose Down\nVACUUM;")},
		// a commented-out directive inside a block comment is not a directive
		"003_commented.up.sql": {Data: []byte("/* -- liteorm:no-transaction */\nVACUUM;\n/*\n-- liteorm:no-transaction\n*/")},
		// a string literal with comment markers doesn't open a comment
		"004_literal.up.sql": {Data: []byte("-- liteorm:no-transaction\nINSERT INTO t VALUES ('/* not a comment');\nSELECT 1;")},
	}
	migs, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ up, down bool }{{true, false}, {true, true}, {false, false}, {true, false}}
	for i, w := range want {
		if migs[i].UpNoTx != w.up || migs[i].DownNoTx != w.down {
			t.Errorf("v%d: UpNoTx=%v DownNoTx=%v, want %v %v", migs[i].Version, migs[i].UpNoTx, migs[i].DownNoTx, w.up, w.down)
		}
	}
	// In a plain (marker-less) file, SQL before the directive is a real statement.
	if _, err := Load(fstest.MapFS{"001_plain.sql": {Data: []byte("/* hdr */ VACUUM;\n-- liteorm:no-transaction")}}); !errors.Is(err, errLateNoTx) {
		t.Fatalf("Load = %v, want the late-directive error", err)
	}
	// A statement after a string literal holding "/*" is still seen as a statement.
	if _, err := Load(fstest.MapFS{"001_lit.up.sql": {Data: []byte("SELECT '/*';\n-- liteorm:no-transaction")}}); !errors.Is(err, errLateNoTx) {
		t.Fatalf("Load = %v, want the late-directive error", err)
	}
}

func TestLoadAnnotationSpelling(t *testing.T) {
	fsys := fstest.MapFS{
		"001_tight.sql":   {Data: []byte("--+goose Up\nCREATE TABLE a (x int);\n--+goose Down\nDROP TABLE a;")},
		"002_spaced.sql":  {Data: []byte("--   +goose   NO   TRANSACTION\n-- +GOOSE   up\nCREATE TABLE b (y int);\n-- +goose    DOWN\nDROP TABLE b;")},
		"003_migrate.sql": {Data: []byte("-- +migrate Up\nCREATE TABLE c (z int);\n-- +migrate   Down   NOTRANSACTION\nDROP TABLE c;")},
		// a word that merely starts with "up" is not the up marker
		"004_upgrade.sql": {Data: []byte("-- +goose Up\nCREATE TABLE d (w int);\n-- +goose upgrade notes\n-- +goose Down\nDROP TABLE d;")},
	}
	migs, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	ups := []string{"CREATE TABLE a (x int);", "CREATE TABLE b (y int);", "CREATE TABLE c (z int);", "CREATE TABLE d (w int);\n-- +goose upgrade notes"}
	downs := []string{"DROP TABLE a;", "DROP TABLE b;", "DROP TABLE c;", "DROP TABLE d;"}
	noTx := []struct{ up, down bool }{{false, false}, {true, true}, {false, true}, {false, false}}
	for i := range migs {
		if got := strings.TrimSpace(migs[i].Up); got != ups[i] {
			t.Errorf("v%d up = %q, want %q", migs[i].Version, got, ups[i])
		}
		if got := strings.TrimSpace(migs[i].Down); got != downs[i] {
			t.Errorf("v%d down = %q, want %q", migs[i].Version, got, downs[i])
		}
		if migs[i].UpNoTx != noTx[i].up || migs[i].DownNoTx != noTx[i].down {
			t.Errorf("v%d: UpNoTx=%v DownNoTx=%v, want %v %v", migs[i].Version, migs[i].UpNoTx, migs[i].DownNoTx, noTx[i].up, noTx[i].down)
		}
	}
}

func TestLoadDirectiveScanning(t *testing.T) {
	fsys := fstest.MapFS{
		// a directive after a block comment on the same line is recognised
		"001_inline.up.sql": {Data: []byte("/* rebuild */ -- liteorm:no-transaction\nVACUUM;")},
		// a liteorm-looking line inside a multi-line string is data, not a directive
		"002_string.up.sql": {Data: []byte("INSERT INTO notes (body) VALUES ('first line\n-- liteorm:anything\nlast line');")},
		// … and inside a dollar-quoted body
		"003_dollar.up.sql": {Data: []byte("CREATE FUNCTION f() RETURNS int AS $body$\n-- liteorm:anything\nSELECT 1;\n$body$ LANGUAGE sql;")},
	}
	migs, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if !migs[0].UpNoTx || migs[1].UpNoTx || migs[2].UpNoTx {
		t.Errorf("UpNoTx = %v %v %v, want true false false", migs[0].UpNoTx, migs[1].UpNoTx, migs[2].UpNoTx)
	}
	// A directive after a statement that closes a multi-line string is late.
	if _, err := Load(fstest.MapFS{"001_late.up.sql": {Data: []byte("SELECT 'a\nb';\n-- liteorm:no-transaction")}}); !errors.Is(err, errLateNoTx) {
		t.Fatalf("Load = %v, want the late-directive error", err)
	}
}

func TestLoadRejectsPreambleSQL(t *testing.T) {
	for name, body := range map[string]string{
		"001_goose.sql":   "SELECT 'preamble';\n-- +goose Up\nCREATE TABLE a (x int);\n-- +goose Down\nDROP TABLE a;",
		"002_migrate.sql": "CREATE TABLE lost (x int);\n-- +migrate Up\nCREATE TABLE b (y int);",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{name: {Data: []byte(body)}})
			if !errors.Is(err, errPreambleSQL) || !strings.Contains(err.Error(), name) {
				t.Fatalf("Load = %v, want the preamble error naming %s", err, name)
			}
		})
	}
}

// TestLoadMarkersSurviveOpenQuotes: a section marker at the start of a line is
// a marker even when the scanner thinks a quote is still open, because a quote
// it cannot read (a backslash escape, a MySQL # comment) or a dollar sign
// inside an identifier must not move the Down SQL into Up.
func TestLoadMarkersSurviveOpenQuotes(t *testing.T) {
	for name, stmt := range map[string]string{
		"mysql backslash escape":   `INSERT INTO t VALUES ('it\'s');`,
		"postgres escape string":   `INSERT INTO t VALUES (E'it\'s');`,
		"mysql hash comment":       `CREATE TABLE t (id int); # don't`,
		"dollar inside identifier": `CREATE TABLE t$x$1 (id int);`,
	} {
		for _, tool := range []string{"goose", "migrate"} {
			t.Run(name+"/"+tool, func(t *testing.T) {
				body := "-- +" + tool + " Up\n" + stmt + "\n-- +" + tool + " Down\n-- liteorm:no-transaction\nDROP TABLE t;\n"
				migs, err := Load(fstest.MapFS{"001_x.sql": {Data: []byte(body)}})
				if err != nil {
					t.Fatal(err)
				}
				m := migs[0]
				if got := strings.TrimSpace(m.Up); got != stmt {
					t.Errorf("Up = %q, want %q", got, stmt)
				}
				if got := strings.TrimSpace(m.Down); got != "-- liteorm:no-transaction\nDROP TABLE t;" {
					t.Errorf("Down = %q, want the DROP TABLE section", got)
				}
				if m.UpNoTx || !m.DownNoTx {
					t.Errorf("UpNoTx, DownNoTx = %v, %v; want false, true", m.UpNoTx, m.DownNoTx)
				}
			})
		}
	}
}

// TestLoadRejectsUnmatchedStatementMarkers: as in goose, a StatementBegin with
// no StatementEnd is an error rather than running the rest of the file as one
// statement, and so is a StatementEnd with no StatementBegin.
func TestLoadRejectsUnmatchedStatementMarkers(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"001_open.sql":     {"-- +goose Up\n-- +goose StatementBegin\nCREATE TABLE a (x int);\nCREATE TABLE b (y int);\n-- +goose Down\nDROP TABLE a;", errNoStatementEnd},
		"002_nested.sql":   {"-- +migrate Up\n-- +migrate StatementBegin\nSELECT 1;\n-- +migrate StatementBegin\nSELECT 2;\n-- +migrate StatementEnd", errNoStatementEnd},
		"003_stray.up.sql": {"SELECT 1;\n-- +goose StatementEnd\nSELECT 2;", errStrayStatementEnd},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(fstest.MapFS{name: {Data: []byte(c.body)}})
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), name) {
				t.Fatalf("Load = %v, want %v naming %s", err, c.want, name)
			}
		})
	}
}
