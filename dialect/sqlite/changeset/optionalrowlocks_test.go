package changeset_test

import (
	"context"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/dialect/sqlite/internal/remotefake"
)

// TestCapture_InheritsOptionalRowLocks: the capture handle has the WithOptionalRowLocks
// setting of the source DB, on a local and on a remote session.
func TestCapture_InheritsOptionalRowLocks(t *testing.T) {
	ctx := context.Background()
	local, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "locks.db"), liteorm.WithOptionalRowLocks(true))
	if err != nil {
		t.Fatal(err)
	}
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "locks.db"))
	if err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]*liteorm.DB{"local": local, "remote": sqlite.WrapDB(sdb, liteorm.WithOptionalRowLocks(true))} {
		t.Cleanup(func() { _ = db.Close() })
		if _, err := changeset.Capture(ctx, db, nil, func(_ context.Context, s liteorm.Session) error {
			if h, ok := s.(interface{ OptionalRowLocks() bool }); !ok || !h.OptionalRowLocks() {
				t.Errorf("%s: the capture handle does not leave row locks out", name)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
