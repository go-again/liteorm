package liteorm

import (
	"context"
	"errors"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// noPlanDialect is SQLite without the QueryPlanExplainer capability.
type noPlanDialect struct{ dialect.Dialect }

// TestErrUnsupported: every error for an operation the backend or the dialect
// cannot perform matches ErrUnsupported (and the standard library's
// errors.ErrUnsupported) and keeps its own message.
func TestErrUnsupported(t *testing.T) {
	ctx := context.Background()
	db := New(noTxConn{}, sqlgen.SQLite)
	_, beginErr := db.Begin(ctx)
	_, beginTxErr := db.BeginTx(ctx, TxOptions{})
	_, planErr := ExplainPlan(ctx, New(noTxConn{}, noPlanDialect{sqlgen.SQLite}), "SELECT 1")
	for _, tc := range []struct {
		name string
		err  error
		msg  string
	}{
		{"ErrNoTransactions", ErrNoTransactions, "liteorm: backend does not support transactions"},
		{"ErrNoConnPinning", ErrNoConnPinning, "liteorm: backend cannot pin a connection"},
		{"ErrNoPing", ErrNoPing, "liteorm: backend cannot ping its database"},
		{"Ping", db.Ping(ctx), "liteorm: backend cannot ping its database"},
		{"Begin", beginErr, "liteorm: backend does not support transactions"},
		{"BeginTx", beginTxErr, "liteorm: backend does not support transactions"},
		{"Transaction", Transaction(ctx, db, func(*BoundTx) error { return nil }), "liteorm: backend does not support transactions"},
		{"RunPinned", db.RunPinned(ctx, func(*DB) error { return nil }), "liteorm: backend cannot pin a connection"},
		{"ExplainPlan", planErr, "liteorm: query plans are not supported by the sqlite dialect"},
	} {
		if tc.err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		if !errors.Is(tc.err, ErrUnsupported) || !errors.Is(tc.err, errors.ErrUnsupported) {
			t.Errorf("%s: %v does not match ErrUnsupported and errors.ErrUnsupported", tc.name, tc.err)
		}
		if tc.err.Error() != tc.msg {
			t.Errorf("%s: message = %q, want %q", tc.name, tc.err, tc.msg)
		}
	}
	for _, err := range []error{ErrUnique, ErrNoRows, ErrReadOnly} {
		if errors.Is(err, ErrUnsupported) {
			t.Errorf("%v matches ErrUnsupported", err)
		}
	}
}
