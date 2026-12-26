package capture

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	liteorm "liteorm.org"
)

// deadlockAttempts is how often a statement runs that ends in a deadlock each time.
const deadlockAttempts = 8

// repeatOnDeadlock runs statement, and runs it again after a deadlock, in which the
// database has undone it. It does so only on a pool of connections. On a transaction, and on
// a pinned connection, which can be in one, more than the statement was undone.
func repeatOnDeadlock(ctx context.Context, sess liteorm.Session, statement func() error) error {
	attempts := 1
	if db, ok := sess.(*liteorm.DB); ok {
		if _, pool := db.Stats(); pool {
			attempts = deadlockAttempts
		}
	}
	for attempt := 1; ; attempt++ {
		err := statement()
		if !errors.Is(err, liteorm.ErrDeadlock) || attempt >= attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w; the last attempt failed: %w", ctx.Err(), err)
		case <-time.After(rand.N(time.Duration(attempt) * 10 * time.Millisecond)):
		}
	}
}
