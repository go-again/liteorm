// Package openrows tracks the results a connection is still sending. A connection of most
// servers runs one statement at a time, and a driver that is asked for a second one waits
// for itself, breaks the connection or leaves a transaction in an unknown state.
package openrows

import (
	"errors"
	"sync"
)

var (
	errOpen = errors.New("liteorm: the rows of another query on this connection are still open, and it runs one statement at a time: read them all or close them first, or run this statement outside the transaction")
	errCut  = errors.New("liteorm: a nested transaction was rolled back while these rows were open, which closed them before their end")
)

// Set is the open results of one connection or transaction. A nil *Set tracks nothing, for
// a pool and for a driver that runs several statements at once.
type Set struct {
	mu   sync.Mutex
	open map[*Result]struct{}
}

// Result is one result of a Set. A nil *Result is one that nothing tracks.
type Result struct {
	set   *Set
	close func() error
	cut   bool // guarded by set.mu
}

// Check returns an error while a result is open.
func (s *Set) Check() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.open) > 0 {
		return errOpen
	}
	return nil
}

// Add tracks a result that closeRows closes, until its Done.
func (s *Set) Add(closeRows func() error) *Result {
	if s == nil {
		return nil
	}
	r := &Result{set: s, close: closeRows}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[*Result]struct{}{}
	}
	s.open[r] = struct{}{}
	return r
}

// Close closes the results that are open, so that a rollback can be sent. Their Err says
// from then on that rows are missing.
func (s *Set) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	open := s.open
	s.open = nil
	for r := range open {
		r.cut = true
	}
	s.mu.Unlock()
	for r := range open {
		_ = r.close()
	}
}

// Done says that the result has been read to its end or closed. It may be called again.
func (r *Result) Done() {
	if r == nil {
		return
	}
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	delete(r.set.open, r)
}

// Err returns an error when Set.Close closed the result.
func (r *Result) Err() error {
	if r == nil {
		return nil
	}
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	if r.cut {
		return errCut
	}
	return nil
}
