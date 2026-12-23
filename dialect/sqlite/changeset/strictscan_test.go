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

// TestCapture_InheritsStrictScan: the capture handle has the WithStrictScan
// setting of the source DB, on a local and on a remote session.
func TestCapture_InheritsStrictScan(t *testing.T) {
	ctx := context.Background()
	local, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "strict.db"), liteorm.WithStrictScan(true))
	if err != nil {
		t.Fatal(err)
	}
	sdb, _, err := remotefake.Open(filepath.Join(t.TempDir(), "strict.db"))
	if err != nil {
		t.Fatal(err)
	}
	for name, db := range map[string]*liteorm.DB{"local": local, "remote": sqlite.WrapDB(sdb, liteorm.WithStrictScan(true))} {
		t.Cleanup(func() { _ = db.Close() })
		if _, err := changeset.Capture(ctx, db, nil, func(_ context.Context, s liteorm.Session) error {
			if h, ok := s.(interface{ StrictScan() bool }); !ok || !h.StrictScan() {
				t.Errorf("%s: the capture handle does not scan strictly", name)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
