package sqlite_test

import (
	"errors"
	"path/filepath"
	"testing"

	gosqlite "gosqlite.org"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// TestAuthorizerDenial: a statement the connection's authorizer refuses fails with
// ErrPermission, which is not retryable.
func TestAuthorizerDenial(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	bound, conn, release, err := sqlite.Pin(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	conn.RegisterAuthorizer(func(op int, _, _, _, _ string) int {
		if op == gosqlite.SQLITE_CREATE_TABLE {
			return gosqlite.SQLITE_DENY
		}
		return gosqlite.SQLITE_OK
	})
	defer conn.RegisterAuthorizer(nil)
	_, err = bound.ExecContext(t.Context(), "CREATE TABLE denied (id INTEGER)")
	if !errors.Is(err, liteorm.ErrPermission) || liteorm.IsRetryable(err) {
		t.Errorf("a denied statement = %v, want ErrPermission, not retryable", err)
	}
}
