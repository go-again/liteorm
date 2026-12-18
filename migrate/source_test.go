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
