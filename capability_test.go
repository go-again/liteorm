package liteorm

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// pinConn is a ConnPinner that hands fn a distinct pinned Querier and records
// that the connection was released.
type pinConn struct {
	noTxConn
	pinned   noTxConn
	released bool
}

func (p *pinConn) RunOnConn(_ context.Context, fn func(Querier) error) error {
	defer func() { p.released = true }()
	return fn(p.pinned)
}

func TestRunPinned(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	pc := &pinConn{}
	db := New(pc, sqlgen.SQLite, WithLogger(log), WithSQLArgs(true))
	errFn := errors.New("fn failed")
	err := db.RunPinned(ctx, func(pinned *DB) error {
		if pinned.Querier() != Querier(pc.pinned) {
			t.Errorf("pinned DB runs on %T, want the pinned Querier", pinned.Querier())
		}
		if pinned.Dialect() != db.Dialect() || pinned.Logger() != log || !pinned.LogArgs() {
			t.Error("pinned DB must carry the parent's dialect, logger and argument logging")
		}
		return errFn
	})
	if !errors.Is(err, errFn) || !pc.released {
		t.Fatalf("RunPinned = %v (released %v), want fn's error and a released connection", err, pc.released)
	}

	if err := New(noTxConn{}, sqlgen.SQLite).RunPinned(ctx, func(*DB) error { return nil }); !errors.Is(err, ErrNoConnPinning) {
		t.Fatalf("RunPinned on a backend without ConnPinner = %v, want ErrNoConnPinning", err)
	}
}
