package liteorm

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestOptionalRowLocksSetting: leaving row locks out is off by default, and a transaction, a
// savepoint nested in it and a pinned handle carry the DB's setting.
func TestOptionalRowLocksSetting(t *testing.T) {
	ctx := context.Background()
	if New(&recConn{}, sqlgen.SQLite).OptionalRowLocks() {
		t.Error("OptionalRowLocks is on by default")
	}
	for _, v := range []bool{true, false} {
		db := New(&recConn{}, sqlgen.SQLite, WithOptionalRowLocks(v))
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if db.OptionalRowLocks() != v || tx.OptionalRowLocks() != v || sp.OptionalRowLocks() != v {
			t.Errorf("WithOptionalRowLocks(%v): DB %v, transaction %v, savepoint %v", v, db.OptionalRowLocks(), tx.OptionalRowLocks(), sp.OptionalRowLocks())
		}
		if err := New(&pinConn{}, sqlgen.SQLite, WithOptionalRowLocks(v)).RunPinned(ctx, func(p *DB) error {
			if p.OptionalRowLocks() != v {
				t.Errorf("WithOptionalRowLocks(%v): pinned handle %v", v, p.OptionalRowLocks())
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
