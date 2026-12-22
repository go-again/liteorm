package liteorm

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestDerivedHandlesCarrySettings: a transaction, a savepoint nested in it and a
// pinned handle carry the dialect, the logger, the WithLogArgs setting and the
// observers of the DB they come from, and log and observe their statements the
// same way.
func TestDerivedHandlesCarrySettings(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := &recObserver{seen: new([]string)}
	pc := &pinConn{}
	db := New(&recConn{rows: 1}, sqlgen.MySQL, WithLogger(log), WithLogArgs(false), WithObserver(o))
	pinnedDB := New(pc, sqlgen.MySQL, WithLogger(log), WithLogArgs(false), WithObserver(o))

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type session interface {
		Session
		ExecContext(context.Context, string, ...any) (Result, error)
	}
	run := func(name string, s session) {
		t.Helper()
		buf.Reset()
		before := len(o.aftr)
		if s.Dialect() != sqlgen.MySQL {
			t.Errorf("%s: dialect = %v, want MySQL", name, s.Dialect())
		}
		if s.Logger() != log {
			t.Errorf("%s: logger not carried", name)
		}
		if _, err := s.ExecContext(ctx, "UPDATE t SET a = ?", "secret-value"); err != nil {
			t.Fatal(err)
		}
		if len(o.aftr) != before+1 {
			t.Errorf("%s: observer saw %d events, want 1", name, len(o.aftr)-before)
		}
		if !strings.Contains(buf.String(), "UPDATE t SET a = ?") {
			t.Errorf("%s: statement not logged: %q", name, buf.String())
		}
		if strings.Contains(buf.String(), "secret-value") {
			t.Errorf("%s: argument value logged despite WithLogArgs(false): %q", name, buf.String())
		}
	}
	run("transaction", tx)
	run("savepoint", sp)
	if err := pinnedDB.RunPinned(ctx, func(p *DB) error {
		if p.LogArgs() {
			t.Error("pinned: WithLogArgs(false) not carried")
		}
		if got := len(p.Observers()); got != 1 {
			t.Errorf("pinned: %d observers, want 1", got)
		}
		run("pinned", p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestBoundTxLogArgs: a transaction and a savepoint nested in it report the
// WithLogArgs setting of the DB they come from, as DB.LogArgs does.
func TestBoundTxLogArgs(t *testing.T) {
	ctx := context.Background()
	for _, v := range []bool{true, false} {
		db := New(&recConn{}, sqlgen.SQLite, WithLogArgs(v))
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tx.LogArgs() != v || sp.LogArgs() != v {
			t.Errorf("WithLogArgs(%v): transaction LogArgs = %v, savepoint LogArgs = %v", v, tx.LogArgs(), sp.LogArgs())
		}
	}
}
