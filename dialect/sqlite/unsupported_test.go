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

func (otherConn) Query(context.Context, string, ...any) (liteorm.Rows, error) {
	return nil, errors.New("sqlite: unexpected query on another dialect")
}

func (otherConn) Exec(context.Context, string, ...any) (liteorm.Result, error) {
	return nil, errors.New("sqlite: unexpected exec on another dialect")
}

// TestUnsupportedBackend: PinNative, PinConn and ExplainPlanNative need the database
// opened in-process by this package; a transaction on it, or a session on
// another dialect, is refused with ErrUnsupportedSession, which matches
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
		if _, _, _, err := sqlite.PinNative(ctx, sess); !errors.Is(err, sqlite.ErrUnsupportedSession) {
			t.Errorf("PinNative on %s: err = %v, want ErrUnsupportedSession", name, err)
		}
		if _, _, _, err := sqlite.PinConn(ctx, sess); !errors.Is(err, sqlite.ErrUnsupportedSession) {
			t.Errorf("PinConn on %s: err = %v, want ErrUnsupportedSession", name, err)
		}
		if _, err := sqlite.ExplainPlanNative(ctx, sess, "SELECT 1"); !errors.Is(err, sqlite.ErrUnsupportedSession) {
			t.Errorf("ExplainPlanNative on %s: err = %v, want ErrUnsupportedSession", name, err)
		}
		if _, _, _, err := sqlite.PinNative(ctx, sess); !errors.Is(err, liteorm.ErrUnsupported) {
			t.Errorf("PinNative on %s: err = %v, want it to match liteorm.ErrUnsupported", name, err)
		}
	}
}
