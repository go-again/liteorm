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
	mu     sync.Mutex
	last   int
	open   []int
	failed error // the error of the last statement that failed since a savepoint last ended
	doubt  error // the error of a statement after which the transaction may be gone
	lost   error // why no statement may run anymore, once the database has ended the transaction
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

// Check returns the error of Lose after it was called, and else ErrEnded unless savepoint
// n is open. The transaction itself, 0, passes until it is lost: its own handle reports
// its end.
func (s *Stack) Check(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost != nil {
		return s.lost
	}
	if n != 0 && !slices.Contains(s.open, n) {
		return ErrEnded
	}
	return nil
}

// End records that savepoint n was released or rolled back to, which ends it
// and every savepoint set after it.
func (s *Stack) End(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = nil // the transaction outlived it
	if i := slices.Index(s.open, n); i >= 0 {
		s.open = s.open[:i]
	}
}

// Failed records err as the error of a statement in the transaction, unless it is nil.
func (s *Stack) Failed(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = err
}

// LastFailed returns the error of the last statement that failed since a savepoint last
// ended, or nil.
func (s *Stack) LastFailed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// Aborted returns err with the error of the last statement that failed since a savepoint
// last ended.
func (s *Stack) Aborted(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return fmt.Errorf("%w: %w", err, s.failed)
	}
	return err
}

// Doubt records err as the error of a statement after which nobody knows whether the
// transaction is still there.
func (s *Stack) Doubt(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doubt = err
}

// Settle returns the error of Doubt, once, for the caller to find out.
func (s *Stack) Settle() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.doubt
	s.doubt = nil
	return err
}

// Lose records that the database has ended the transaction, which its handles don't know:
// a statement they sent would run outside any transaction, and stay. From here on Check
// returns an error that wraps sentinel and the error of the last statement that failed
// since a savepoint ended, or cause when none has, and so does Lose.
func (s *Stack) Lose(sentinel, cause error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		cause = s.failed
	}
	if s.lost == nil {
		s.lost = fmt.Errorf("%w, after the error: %w", sentinel, cause)
	}
	return s.lost
}
