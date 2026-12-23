package liteorm

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestStrictScanSetting: strict scanning is off by default, and a transaction, a
// savepoint nested in it and a pinned handle carry the DB's setting.
func TestStrictScanSetting(t *testing.T) {
	ctx := context.Background()
	if New(&recConn{}, sqlgen.SQLite).StrictScan() {
		t.Error("StrictScan is on by default")
	}
	for _, v := range []bool{true, false} {
		db := New(&recConn{}, sqlgen.SQLite, WithStrictScan(v))
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if db.StrictScan() != v || tx.StrictScan() != v || sp.StrictScan() != v {
			t.Errorf("WithStrictScan(%v): DB %v, transaction %v, savepoint %v", v, db.StrictScan(), tx.StrictScan(), sp.StrictScan())
		}
		if err := New(&pinConn{}, sqlgen.SQLite, WithStrictScan(v)).RunPinned(ctx, func(p *DB) error {
			if p.StrictScan() != v {
				t.Errorf("WithStrictScan(%v): pinned handle %v", v, p.StrictScan())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
