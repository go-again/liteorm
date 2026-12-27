package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestPinNative_InheritsStrictScan: a handle from PinNative or PinConn has the
// WithStrictScan setting of the DB it is pinned from.
func TestPinNative_InheritsStrictScan(t *testing.T) {
	ctx := context.Background()
	for _, v := range []bool{true, false} {
		db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pin.db"), liteorm.WithStrictScan(v))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		for name, pin := range pinners {
			bound, release, err := pin(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if bound.StrictScan() != v {
				t.Errorf("%s: StrictScan = %v, want %v", name, bound.StrictScan(), v)
			}
			if err := release(); err != nil {
				t.Error(err)
			}
		}
	}
}
