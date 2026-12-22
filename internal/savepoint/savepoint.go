// Package savepoint tracks which savepoints of a transaction are open, so every
// backend gives the same answer when they end out of order. SQL keeps
// savepoints on a stack: releasing or rolling back to one also ends every
// savepoint set after it.
package savepoint

import (
	"database/sql"
	"fmt"
	"slices"
	"sync"
)

// ErrEnded is returned for the use of a savepoint that is no longer open. It
// wraps sql.ErrTxDone, as the use of a finished transaction does.
var ErrEnded = fmt.Errorf("liteorm: the savepoint was committed or rolled back, or ended with one opened before it: %w", sql.ErrTxDone)

// Stack is the open savepoints of one transaction, numbered from 1 in the order
// they were set; a number is never reused. The number 0 stands for the
// transaction itself. The zero value is ready to use.
type Stack struct {
	mu   sync.Mutex
	last int
	open []int
}

// Next returns the number of the next savepoint, which is unique within the
// transaction. The savepoint is open once Push records it.
func (s *Stack) Next() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last++
	return s.last
}

// Push records that savepoint n is set.
func (s *Stack) Push(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open = append(s.open, n)
}

// Check returns ErrEnded unless savepoint n is open. The transaction itself, 0,
// always passes: its own handle reports its end.
func (s *Stack) Check(n int) error {
	if n == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.open, n) {
		return ErrEnded
	}
	return nil
}

// End records that savepoint n was released or rolled back to, which ends it
// and every savepoint set after it.
func (s *Stack) End(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.open, n); i >= 0 {
		s.open = s.open[:i]
	}
}
