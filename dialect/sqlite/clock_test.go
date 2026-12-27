package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestPinNative_InheritsClock: a handle from PinNative or PinConn has the clock of the DB it is
// pinned from.
func TestPinNative_InheritsClock(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pin.db"), liteorm.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for name, pin := range pinners {
		bound, release, err := pin(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if got := bound.Now(); got != now {
			t.Errorf("%s: Now = %v, want %v", name, got, now)
		}
		if err := release(); err != nil {
			t.Error(err)
		}
	}
}
