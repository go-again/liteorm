package orm

import (
	"errors"
	"fmt"
	"testing"

	liteorm "liteorm.org"
)

// TestUnlockedReadIsTriedAgain: a read of the catalog that another session's change made fail
// for the moment is tried again, a few times, but not in a caller's transaction, nor after any
// other error.
func TestUnlockedReadIsTriedAgain(t *testing.T) {
	deadlock, other := fmt.Errorf("victim: %w", liteorm.ErrDeadlock), errors.New("other")
	for _, c := range []struct {
		name  string
		sess  liteorm.Session
		errs  []error // of the reads in turn, the last one for the rest
		reads int
	}{
		{"fine", (*liteorm.DB)(nil), []error{nil}, 1},
		{"deadlocks", (*liteorm.DB)(nil), []error{deadlock, deadlock, nil}, 3},
		{"deadlocks without end", (*liteorm.DB)(nil), []error{deadlock}, schemaAttempts},
		{"another error", (*liteorm.DB)(nil), []error{other, nil}, 1},
		{"a transaction", (*liteorm.Tx)(nil), []error{deadlock, nil}, 1},
	} {
		reads := 0
		var last error
		got, err := unlocked(t.Context(), c.sess, func() (int, error) {
			last = c.errs[min(reads, len(c.errs)-1)]
			reads++
			return reads, last
		})
		if reads != c.reads || got != reads || !errors.Is(err, last) {
			t.Errorf("%s: %d reads, want %d; %v, want %v", c.name, reads, c.reads, err, last)
		}
	}
}
