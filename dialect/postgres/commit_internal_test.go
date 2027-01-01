package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	liteorm "liteorm.org"
)

// failingCommit is a transaction whose Commit returns err.
type failingCommit struct {
	pgx.Tx
	err error
}

func (t failingCommit) Commit(context.Context) error { return t.err }

// unsent is an error of pgx from before anything was sent.
type unsent struct{ error }

func (unsent) SafeToRetry() bool { return true }

// TestCommitUnknownResult: a COMMIT that may have been sent and got no answer, or one that
// says that nobody knows, matches ErrUnknownResult, and no other does.
func TestCommitUnknownResult(t *testing.T) {
	for _, tt := range []struct {
		err     error
		unknown bool
	}{
		{nil, false},
		{io.ErrUnexpectedEOF, true},
		{&pgconn.PgError{Code: "08007"}, true},
		{&pgconn.PgError{Code: "40003"}, true},
		{&pgconn.PgError{Code: "40001"}, false},
		{&pgconn.PgError{Code: "57P01"}, false},
		{unsent{errors.New("conn closed")}, false},
		{pgx.ErrTxClosed, false},
		{fmt.Errorf("commit: %w", pgx.ErrTxCommitRollback), false},
	} {
		err := commit(t.Context(), failingCommit{err: tt.err})
		if errors.Is(err, liteorm.ErrUnknownResult) != tt.unknown || !errors.Is(err, tt.err) {
			t.Errorf("%v → %v, want an unknown result: %v", tt.err, err, tt.unknown)
		}
		if tt.unknown && liteorm.IsRetryable(normalizeError(err)) {
			t.Errorf("%v is retryable", err)
		}
	}
}
