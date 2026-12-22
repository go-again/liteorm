package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
)

// otherConn is a Querier for a session on another dialect; it is never reached.
type otherConn struct{}

func (otherConn) QueryContext(context.Context, string, ...any) (liteorm.Rows, error) {
	return nil, errors.New("sqlite: unexpected query on another dialect")
}

func (otherConn) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	return nil, errors.New("sqlite: unexpected exec on another dialect")
}

// TestUnsupportedBackend: Pin, PinConn and ExplainPlanNative need the database
// opened in-process by this package; a transaction on it, or a session on
// another dialect, is refused with ErrUnsupportedBackend, which matches
// liteorm.ErrUnsupported.
func TestUnsupportedBackend(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "unsupported.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for name, sess := range map[string]liteorm.Session{
		"a transaction":                tx,
		"a session on another dialect": liteorm.New(otherConn{}, sqlgen.Postgres),
	} {
		if _, _, _, err := sqlite.Pin(ctx, sess); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
			t.Errorf("Pin on %s: err = %v, want ErrUnsupportedBackend", name, err)
		}
		if _, _, _, err := sqlite.PinConn(ctx, sess); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
			t.Errorf("PinConn on %s: err = %v, want ErrUnsupportedBackend", name, err)
		}
		if _, err := sqlite.ExplainPlanNative(ctx, sess, "SELECT 1"); !errors.Is(err, sqlite.ErrUnsupportedBackend) {
			t.Errorf("ExplainPlanNative on %s: err = %v, want ErrUnsupportedBackend", name, err)
		}
		if _, _, _, err := sqlite.Pin(ctx, sess); !errors.Is(err, liteorm.ErrUnsupported) {
			t.Errorf("Pin on %s: err = %v, want it to match liteorm.ErrUnsupported", name, err)
		}
	}
}
