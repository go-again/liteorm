package pinned

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	liteorm "liteorm.org"
)

type fakeRows struct {
	liteorm.Rows
	closed int
}

func (r *fakeRows) Close() error { r.closed++; return nil }

// fakeTx ends once; a later Commit or Rollback returns sql.ErrTxDone.
type fakeTx struct {
	liteorm.BackendTx
	commitErr  error
	staysOpen  bool // a Commit that fails leaves the transaction open
	done       bool
	rolledBack bool
}

func (t *fakeTx) Commit(context.Context) error {
	if t.done {
		return sql.ErrTxDone
	}
	t.done = t.commitErr == nil || !t.staysOpen
	return t.commitErr
}

func (t *fakeTx) Rollback(ctx context.Context) error {
	if t.done {
		return sql.ErrTxDone
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.done, t.rolledBack = true, true
	return nil
}

func TestScope_EndClosesWhatIsOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := NewScope()
	left, closed, openTx := &fakeRows{}, &fakeRows{}, &fakeTx{}
	if _, err := s.Rows(left); err != nil {
		t.Fatal(err)
	}
	r, err := s.Rows(closed)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if _, err := s.Tx(ctx, openTx); err != nil {
		t.Fatal(err)
	}
	cancel() // a done context does not keep the transaction open
	if err := s.End(ctx); !errors.Is(err, errOpenTx) {
		t.Errorf("End = %v, want it to report the open transaction", err)
	}
	if left.closed != 1 || closed.closed != 1 || !openTx.rolledBack {
		t.Errorf("open rows closed %d times, closed rows %d times, tx rolled back %v; want 1, 1, true", left.closed, closed.closed, openTx.rolledBack)
	}
}

func TestScope_EndAfterFinishedTx(t *testing.T) {
	ctx := context.Background()
	s := NewScope()
	for _, f := range []*fakeTx{{}, {commitErr: errors.New("commit refused")}} {
		tx, err := s.Tx(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		_ = tx.Commit(ctx)
	}
	if err := s.End(ctx); err != nil {
		t.Errorf("End after every transaction finished = %v, want nil", err)
	}
}

// TestScope_EndAfterFailedCommit: a transaction a failed Commit left open is
// still rolled back.
func TestScope_EndAfterFailedCommit(t *testing.T) {
	ctx := context.Background()
	s := NewScope()
	refused := errors.New("commit refused")
	f := &fakeTx{commitErr: refused, staysOpen: true}
	tx, err := s.Tx(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); !errors.Is(err, refused) {
		t.Fatalf("Commit = %v, want its own error", err)
	}
	if err := s.End(ctx); !errors.Is(err, errOpenTx) {
		t.Errorf("End = %v, want it to report the open transaction", err)
	}
	if !f.rolledBack {
		t.Error("End left the transaction open")
	}
}

func TestScope_UseAfterEnd(t *testing.T) {
	ctx := context.Background()
	s := NewScope()
	if err := s.Check(); err != nil {
		t.Fatalf("Check before End: %v", err)
	}
	if err := s.End(ctx); err != nil {
		t.Fatal(err)
	}
	r, tx := &fakeRows{}, &fakeTx{}
	_, rowsErr := s.Rows(r)
	_, txErr := s.Tx(ctx, tx)
	for name, err := range map[string]error{"Check": s.Check(), "Rows": rowsErr, "Tx": txErr} {
		if !errors.Is(err, ErrReleased) || !errors.Is(err, sql.ErrConnDone) {
			t.Errorf("%s after End = %v, want ErrReleased matching sql.ErrConnDone", name, err)
		}
	}
	if r.closed != 1 || !tx.rolledBack {
		t.Errorf("rows closed %d times, tx rolled back %v; want 1, true", r.closed, tx.rolledBack)
	}
}

// TestScope_Nil: a nil Scope passes everything through.
func TestScope_Nil(t *testing.T) {
	ctx := context.Background()
	var s *Scope
	r, tx := &fakeRows{}, &fakeTx{}
	if got, err := s.Rows(r); got != liteorm.Rows(r) || err != nil {
		t.Errorf("Rows = %v, %v", got, err)
	}
	if got, err := s.Tx(ctx, tx); got != liteorm.BackendTx(tx) || err != nil {
		t.Errorf("Tx = %v, %v", got, err)
	}
	if s.Check() != nil || s.End(ctx) != nil {
		t.Error("Check or End on a nil Scope returned an error")
	}
}
