package savepoint

import (
	"database/sql"
	"errors"
	"testing"
)

func TestStack(t *testing.T) {
	var s Stack
	open := func() int { n := s.Next(); s.Push(n); return n }
	a, b, c := open(), open(), open()
	if a == b || b == c || a == 0 {
		t.Fatalf("numbers %d, %d, %d: want them distinct and not 0", a, b, c)
	}
	s.End(b) // ends c, set after it, and leaves a open
	if err := s.Check(a); err != nil {
		t.Errorf("a after b ended: %v", err)
	}
	for _, n := range []int{b, c} {
		if err := s.Check(n); !errors.Is(err, ErrEnded) || !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("savepoint %d: err = %v, want ErrEnded matching sql.ErrTxDone", n, err)
		}
	}
	if d := open(); d == b || d == c {
		t.Errorf("number %d was reused", d)
	}
	if n := s.Next(); s.Check(n) == nil {
		t.Error("a savepoint that was never set is open")
	}
	if err := s.Check(0); err != nil {
		t.Errorf("the transaction itself: %v", err)
	}
}
