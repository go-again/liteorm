// Package openrows counts the results a connection is still sending. A connection of most
// servers runs one statement at a time, and a driver that is asked for a second one waits
// for itself, breaks the connection or leaves a transaction in an unknown state.
package openrows

import (
	"errors"
	"sync/atomic"
)

var errOpen = errors.New("liteorm: the rows of another query on this connection are still open, and it runs one statement at a time: read them all or close them first, or run this statement outside the transaction")

// Count is the number of open results of one connection or transaction. A nil *Count
// counts nothing, for a pool and for a driver that runs several statements at once.
type Count struct{ n atomic.Int32 }

// Check returns an error while a result is open.
func (c *Count) Check() error {
	if c != nil && c.n.Load() > 0 {
		return errOpen
	}
	return nil
}

// Open counts a result. The function it returns, which may be called more than once, says
// that the result has been read to its end or closed.
func (c *Count) Open() (closed func()) {
	if c == nil {
		return func() {}
	}
	c.n.Add(1)
	var done atomic.Bool
	return func() {
		if !done.Swap(true) {
			c.n.Add(-1)
		}
	}
}
