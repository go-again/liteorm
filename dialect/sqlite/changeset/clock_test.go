package changeset_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/dialect/sqlite/internal/remotefake"
)

// TestCapture_InheritsClock: the capture handle has the clock of the source DB, on
// a local and on a remote session.
func TestCapture_InheritsClock(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	clock := liteorm.WithClock(func() time.Time { return now })
	local, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "clock.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "clock.db"))
	if err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]*liteorm.DB{"local": local, "remote": sqlite.WrapDB(sdb, clock)} {
		t.Cleanup(func() { _ = db.Close() })
		if _, err := changeset.Capture(ctx, db, nil, func(_ context.Context, s liteorm.Session) error {
			if h, ok := s.(interface{ Now() time.Time }); !ok || h.Now() != now {
				t.Errorf("%s: the capture handle does not have the clock", name)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
