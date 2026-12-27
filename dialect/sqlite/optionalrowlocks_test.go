package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestPinNative_InheritsOptionalRowLocks: a handle from PinNative or PinConn has the
// WithOptionalRowLocks setting of the DB it is pinned from.
func TestPinNative_InheritsOptionalRowLocks(t *testing.T) {
	ctx := context.Background()
	for _, v := range []bool{true, false} {
		db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pin.db"), liteorm.WithOptionalRowLocks(v))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		for name, pin := range pinners {
			bound, release, err := pin(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if bound.OptionalRowLocks() != v {
				t.Errorf("%s: OptionalRowLocks = %v, want %v", name, bound.OptionalRowLocks(), v)
			}
			if err := release(); err != nil {
				t.Error(err)
			}
		}
	}
}
