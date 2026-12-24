package liteorm

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestNullAsZeroSetting: reading NULL as zero is off by default, and a transaction, a
// savepoint nested in it and a pinned handle carry the DB's setting.
func TestNullAsZeroSetting(t *testing.T) {
	ctx := context.Background()
	if New(&recConn{}, sqlgen.SQLite).NullAsZero() {
		t.Error("NullAsZero is on by default")
	}
	for _, v := range []bool{true, false} {
		db := New(&recConn{}, sqlgen.SQLite, WithNullAsZero(v))
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if db.NullAsZero() != v || tx.NullAsZero() != v || sp.NullAsZero() != v {
			t.Errorf("WithNullAsZero(%v): DB %v, transaction %v, savepoint %v", v, db.NullAsZero(), tx.NullAsZero(), sp.NullAsZero())
		}
		if err := New(&pinConn{}, sqlgen.SQLite, WithNullAsZero(v)).RunPinned(ctx, func(p *DB) error {
			if p.NullAsZero() != v {
				t.Errorf("WithNullAsZero(%v): pinned handle %v", v, p.NullAsZero())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
