package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	liteorm "liteorm.org"
)

func TestNormalizeError(t *testing.T) {
	for _, c := range []struct {
		code string
		want error
	}{
		{"23505", liteorm.ErrUnique},
		{"23503", liteorm.ErrForeignKey},
		{"23001", liteorm.ErrForeignKey},
		{"23502", liteorm.ErrNotNull},
		{"23514", liteorm.ErrCheck},
		{"23P01", liteorm.ErrExclusion},
		{"40P01", liteorm.ErrDeadlock},
		{"40001", liteorm.ErrSerialization},
		{"55P03", liteorm.ErrLockTimeout},
		{"25006", liteorm.ErrReadOnly},
		{"42501", liteorm.ErrPermission},
		{"28P01", liteorm.ErrAuthentication},
		{"28000", liteorm.ErrAuthentication},
	} {
		pg := &pgconn.PgError{Code: c.code}
		got := normalizeError(pg)
		if !errors.Is(got, c.want) {
			t.Errorf("SQLSTATE %s → %v, want errors.Is %v", c.code, got, c.want)
		}
		if want := c.want.Error() + ": " + pg.Error(); got.Error() != want {
			t.Errorf("SQLSTATE %s: message %q, want %q", c.code, got.Error(), want)
		}
		var back *pgconn.PgError
		if !errors.As(got, &back) || back != pg {
			t.Errorf("SQLSTATE %s: driver error not reachable via errors.As", c.code)
		}
	}
	if normalizeError(nil) != nil {
		t.Error("nil must stay nil")
	}
	if got := normalizeError(&pgconn.PgError{Code: "42P01"}); errors.Is(got, liteorm.ErrLockTimeout) || errors.Is(got, liteorm.ErrDeadlock) {
		t.Error("an unmapped SQLSTATE must pass through")
	}
	for message, want := range map[string]bool{"SASL authentication failed": true, "no such user": true, "unsupported startup parameter: lock_timeout": false} {
		if got := normalizeError(&pgconn.PgError{Code: "08P01", Message: message}); errors.Is(got, liteorm.ErrAuthentication) != want {
			t.Errorf("08P01 %q → %v, want ErrAuthentication: %t", message, got, want)
		}
	}
	for _, err := range []error{pgx.ErrTxClosed, fmt.Errorf("commit: %w", pgx.ErrTxClosed)} {
		if got := normalizeError(err); !errors.Is(got, sql.ErrTxDone) || !errors.Is(got, pgx.ErrTxClosed) {
			t.Errorf("%v → %v, want it to match sql.ErrTxDone and pgx.ErrTxClosed", err, got)
		}
	}
}
