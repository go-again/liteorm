package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestAccessors_SessionKinds: Native reaches the gosqlite database only through
// a handle opened in-process, SQLDB reaches the *sql.DB through a local or a
// remote handle, and neither reaches through a transaction or a pinned
// connection.
// Both kinds of handle report pool statistics; a pinned one does not.
func TestAccessors_SessionKinds(t *testing.T) {
	ctx := context.Background()
	local := openReadOnlyTest(t)
	remote := openRemoteFake(t)

	check := func(name string, sess liteorm.Session, wantConn, wantRaw bool) {
		t.Helper()
		if _, ok := sqlite.Native(sess); ok != wantConn {
			t.Errorf("%s: Native ok = %v, want %v", name, ok, wantConn)
		}
		if _, ok := sqlite.SQLDB(sess); ok != wantRaw {
			t.Errorf("%s: SQLDB ok = %v, want %v", name, ok, wantRaw)
		}
	}
	check("local", local, true, true)
	check("remote", remote, false, true)

	for name, db := range map[string]*liteorm.DB{"local": local, "remote": remote} {
		if _, ok := db.Stats(); !ok {
			t.Errorf("%s: Stats unavailable", name)
		}
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		check(name+" transaction", tx, false, false)
		_ = tx.Rollback(ctx)
		if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
			check(name+" pinned", p, false, false)
			if _, ok := p.Stats(); ok {
				t.Errorf("%s pinned: Stats available, want none on one connection", name)
			}
			return p.RunPinned(ctx, func(inner *liteorm.DB) error {
				if inner.Querier() != p.Querier() {
					t.Errorf("%s pinned: RunPinned on a pinned handle took another connection", name)
				}
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
	}

	bound, _, release, err := sqlite.PinNative(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	check("PinNative", bound, false, false)

	other, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "other.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	g1, _ := sqlite.Native(local)
	g2, _ := sqlite.Native(other)
	if g1 == g2 {
		t.Error("Conn returned the same database for two handles")
	}
}
