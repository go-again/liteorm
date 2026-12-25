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

func TestStackLost(t *testing.T) {
	sentinel, old, last, cause := errors.New("lost"), errors.New("old"), errors.New("last"), errors.New("cause")
	for _, tt := range []struct {
		name string
		do   func(*Stack)
		want error
	}{
		{"no statement failed", func(*Stack) {}, cause},
		{"the last failure", func(s *Stack) { s.Failed(old); s.Failed(last); s.Failed(nil) }, last},
		{"a failure the transaction outlived", func(s *Stack) {
			n := s.Next()
			s.Push(n)
			s.Failed(old)
			s.End(n)
		}, cause},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var s Stack
			n := s.Next()
			s.Push(n)
			tt.do(&s)
			if err := s.Check(0); err != nil {
				t.Fatalf("before Lose: %v", err)
			}
			lost := s.Lose(sentinel, cause)
			if !errors.Is(lost, sentinel) || !errors.Is(lost, tt.want) || errors.Is(lost, old) {
				t.Errorf("Lose: %v, want it to wrap %v and %v", lost, sentinel, tt.want)
			}
			s.Failed(old)
			if again := s.Lose(sentinel, old); again != lost {
				t.Errorf("Lose again: %v, want %v", again, lost)
			}
			for _, n := range []int{0, n} {
				if err := s.Check(n); err != lost {
					t.Errorf("Check(%d): %v, want %v", n, err, lost)
				}
			}
		})
	}
}
